package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
)

// JSON-RPC 2.0 over the route table.
//
// POST /rpc takes a JSON-RPC request (or a batch of them) and answers it by
// calling the SAME handler the REST route would — the method name is the
// route's OpenAPI operationId (get_info, get_balance_address, post_send, …),
// and "rpc.discover" lists them. Nothing here re-implements an endpoint, so the
// two surfaces cannot disagree: a method exists exactly when its route does,
// requires the token exactly when the route does, and returns exactly what the
// route returns as its `result`.
//
// Params are an object. Keys naming a path parameter fill the path; for a GET
// the rest become query parameters, and for a POST the rest are the request
// body. A non-2xx answer from the route becomes a JSON-RPC error whose code is
// -32000 minus nothing clever: the HTTP status travels in error.data.status.

// RPCRequest is one JSON-RPC 2.0 call.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// RPCResponse is one JSON-RPC 2.0 answer.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
	ID      json.RawMessage `json:"id"`
}

// RPCMethod describes one method for rpc.discover.
type RPCMethod struct {
	Method  string   `json:"method"`
	HTTP    string   `json:"http"` // the REST route it is layered over
	Auth    bool     `json:"auth"`
	Summary string   `json:"summary"`
	Params  []string `json:"params,omitempty"`
}

const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcServerError    = -32000
	maxRPCBatch       = 20
)

// rpcRoutes are the routes callable over JSON-RPC: every JSON endpoint except
// the RPC endpoint itself.
func (s *Server) rpcRoutes() map[string]route {
	out := map[string]route{}
	for _, rt := range s.routes() {
		if rt.Pattern == "/rpc" || (rt.ContentType != "" && rt.ContentType != "application/json") {
			continue
		}
		out[operationID(rt)] = rt
	}
	return out
}

func (s *Server) jsonRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTxBody))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			writeJSON(w, http.StatusOK, rpcFail(nil, rpcParseError, "parse error: "+err.Error(), nil))
			return
		}
		if len(batch) == 0 || len(batch) > maxRPCBatch {
			writeJSON(w, http.StatusOK, rpcFail(nil, rpcInvalidRequest,
				fmt.Sprintf("a batch must hold 1..%d calls", maxRPCBatch), nil))
			return
		}
		out := make([]RPCResponse, 0, len(batch))
		for _, raw := range batch {
			if resp, ok := s.rpcOne(r, raw); ok {
				out = append(out, resp)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusNoContent) // a batch of notifications
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	resp, ok := s.rpcOne(r, trimmed)
	if !ok {
		w.WriteHeader(http.StatusNoContent) // a notification gets no answer
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func rpcFail(id json.RawMessage, code int, msg string, data any) RPCResponse {
	if id == nil {
		id = json.RawMessage("null")
	}
	return RPCResponse{JSONRPC: "2.0", Error: &RPCError{Code: code, Message: msg, Data: data}, ID: id}
}

// rpcOne answers one call. The bool is false for a notification (no id).
func (s *Server) rpcOne(outer *http.Request, raw []byte) (RPCResponse, bool) {
	var req RPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return rpcFail(nil, rpcParseError, "parse error: "+err.Error(), nil), true
	}
	notification := len(req.ID) == 0
	if req.JSONRPC != "2.0" || req.Method == "" {
		return rpcFail(req.ID, rpcInvalidRequest, `want {"jsonrpc":"2.0","method":...}`, nil), true
	}

	if req.Method == "rpc.discover" {
		methods := s.rpcMethods()
		data, _ := json.Marshal(methods)
		return RPCResponse{JSONRPC: "2.0", Result: data, ID: req.ID}, !notification
	}
	rt, ok := s.rpcRoutes()[req.Method]
	if !ok {
		return rpcFail(req.ID, rpcMethodNotFound, "no such method (see rpc.discover)", nil), !notification
	}

	params := map[string]json.RawMessage{}
	if len(req.Params) > 0 && string(req.Params) != "null" {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcFail(req.ID, rpcInvalidParams, "params must be an object", nil), !notification
		}
	}

	// Fill the path, then route the remaining params to the query or the body.
	path := rt.Path
	for _, p := range rt.Params {
		if p.In != "path" {
			continue
		}
		v, ok := params[p.Name]
		if !ok {
			return rpcFail(req.ID, rpcInvalidParams, "missing param "+p.Name, nil), !notification
		}
		delete(params, p.Name)
		path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(scalarString(v)), 1)
	}
	method := rt.Methods[0]
	var body io.Reader
	if method == http.MethodGet {
		q := url.Values{}
		for k, v := range params {
			q.Set(k, scalarString(v))
		}
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
	} else {
		data, _ := json.Marshal(params)
		body = bytes.NewReader(data)
	}

	inner := httptest.NewRequest(method, path, body)
	inner = inner.WithContext(outer.Context())
	inner.RemoteAddr = outer.RemoteAddr
	inner.Host = outer.Host
	if a := outer.Header.Get("Authorization"); a != "" {
		inner.Header.Set("Authorization", a)
	}
	if k := outer.Header.Get("Idempotency-Key"); k != "" {
		inner.Header.Set("Idempotency-Key", k)
	}
	inner.Header.Set("Content-Type", "application/json")
	// A call is charged what the same request would cost over REST. The outer
	// POST /rpc paid one token whatever it carried, which made a batch of twenty
	// snapshot reads cost the same as one cheap read.
	if s.limiter != nil {
		if ok, _ := s.limiter.allowN(clientKey(outer), routeCost(inner)); !ok {
			return rpcFail(req.ID, rpcServerError, "rate limit exceeded; slow down",
				map[string]int{"status": http.StatusTooManyRequests}), !notification
		}
	}
	rec := httptest.NewRecorder()
	rt.handler(rec, inner)

	result := bytes.TrimSpace(rec.Body.Bytes())
	if rec.Code < 200 || rec.Code > 299 {
		var e ErrorResponse
		_ = json.Unmarshal(result, &e)
		if e.Error == "" {
			e.Error = http.StatusText(rec.Code)
		}
		return rpcFail(req.ID, rpcServerError, e.Error, map[string]int{"status": rec.Code}), !notification
	}
	if len(result) == 0 || !json.Valid(result) {
		result = []byte("null")
	}
	return RPCResponse{JSONRPC: "2.0", Result: result, ID: req.ID}, !notification
}

// scalarString renders a JSON param as the string a URL carries: a JSON string
// unquoted, anything else as written.
func scalarString(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(v))
}

func (s *Server) rpcMethods() []RPCMethod {
	var out []RPCMethod
	for name, rt := range s.rpcRoutes() {
		m := RPCMethod{Method: name, HTTP: rt.Methods[0] + " " + rt.Path, Auth: rt.Auth, Summary: rt.Summary}
		for _, p := range rt.Params {
			m.Params = append(m.Params, p.Name)
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Method < out[j].Method })
	return out
}
