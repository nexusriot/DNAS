package api

import (
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// What stands between a web page and the node's wallet.
//
// The API's write endpoints spend coin. Until this file existed the only thing
// guarding them was an optional bearer token, and the default was no token on
// every interface — so anyone who could reach port 8080 could drain the wallet
// with one POST. Three separate holes had to be closed, and each needs a
// different check:
//
//   - REACHABILITY. The default bind is now loopback, and a non-loopback bind
//     without a token is refused at startup (CheckBind) unless the operator says
//     -insecure. That is the remote attacker.
//
//   - CSRF. A page in the operator's own browser can POST to localhost:8080. A
//     "simple" request (text/plain, form-encoded) needs no CORS preflight, so
//     the browser sends it and the node executes it even though the page can't
//     read the answer. Writes therefore require Content-Type: application/json
//     (which forces a preflight this server never approves) and refuse any
//     request whose Origin or Sec-Fetch-Site says it came from another site.
//
//   - DNS REBINDING. A page at evil.example can re-point evil.example at
//     127.0.0.1 after it loads, and from then on its requests are same-origin as
//     far as the browser is concerned — the Origin checks above pass. What
//     still gives it away is the Host header, which says evil.example. So every
//     request (reads too: the wallet address and balance are worth stealing)
//     must name a host this node answers to: a loopback name, an IP literal
//     (an attacker cannot make a browser send one for a name it controls), or a
//     name listed with -api-allowed-hosts.

// ErrInsecureBind is what CheckBind returns for a public bind with no token.
var ErrInsecureBind = errors.New("refusing to serve the API on a non-loopback address without DNAS_API_TOKEN " +
	"(anyone who can reach it could spend this node's wallet); set a token, bind to 127.0.0.1, or pass -insecure")

// DefaultAPIAddr is where the API listens when not told otherwise: loopback
// only, so a fresh node is not reachable from the network at all.
const DefaultAPIAddr = "127.0.0.1:8080"

// BindIsLoopback reports whether a listen address only accepts connections from
// this machine. An empty host (":8080"), 0.0.0.0 and :: are every interface;
// "localhost" counts as loopback; any other host name is treated as public,
// because what it resolves to is not something this check can pin.
func BindIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CheckBind decides whether the API may listen on addr. A loopback bind is
// always allowed; anything else needs a token, or an explicit -insecure from an
// operator who has put something else in front of it.
func CheckBind(addr string, authEnabled, insecure bool) error {
	if BindIsLoopback(addr) || authEnabled || insecure {
		return nil
	}
	return fmt.Errorf("%w (asked to listen on %q)", ErrInsecureBind, addr)
}

// SetAllowedHosts adds host names the API answers to beyond the loopback names
// and IP literals it always accepts. "*" switches Host checking off entirely —
// only sensible behind a proxy that does it instead.
func (s *Server) SetAllowedHosts(hosts []string) {
	if s.allowedHosts == nil {
		s.allowedHosts = map[string]bool{}
	}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if h == "*" {
			s.anyHost = true
			continue
		}
		s.allowedHosts[stripPort(h)] = true
	}
}

// stripPort returns the host part of a Host header or host:port, without the
// brackets an IPv6 literal carries.
func stripPort(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

// hostAllowed is the DNS-rebinding check.
func (s *Server) hostAllowed(hostHeader string) bool {
	if s.anyHost {
		return true
	}
	h := strings.ToLower(stripPort(hostHeader))
	if h == "" {
		// HTTP/1.0 without a Host: no browser sends this, and nothing can have
		// rebound a name that is not there.
		return true
	}
	if net.ParseIP(h) != nil {
		return true
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	return s.allowedHosts[h]
}

// safeMethod reports whether a method only reads.
func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// crossSite reports why a state-changing request looks like it came from
// another site, or "" when it does not.
func crossSite(r *http.Request) string {
	// Sec-Fetch-Site is set by the browser and cannot be forged by a page. Only
	// "same-origin" (the explorer) and "none" (typed by the user) are ours;
	// "same-site" includes every other port on localhost, which is exactly the
	// other dev server an attack would come from.
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "same-origin", "none":
	default:
		return "cross-site request refused (Sec-Fetch-Site: " + site + ")"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return "" // not a browser, or a same-origin GET-style navigation
	}
	if origin == "null" {
		return "cross-site request refused (opaque Origin)"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return "cross-site request refused (malformed Origin)"
	}
	if !strings.EqualFold(u.Host, r.Host) {
		return "cross-site request refused (Origin " + origin + " is not this node)"
	}
	return ""
}

// jsonContentType reports whether the request declares a JSON body.
func jsonContentType(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// protect applies the Host, CSRF and content-type rules described at the top
// of this file in front of every handler.
func (s *Server) protect(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostAllowed(r.Host) {
			writeErr(w, http.StatusForbidden, fmt.Sprintf(
				"host %q is not one this node answers to (DNS rebinding protection); "+
					"add it with -api-allowed-hosts", stripPort(r.Host)))
			return
		}
		if !safeMethod(r.Method) {
			if why := crossSite(r); why != "" {
				writeErr(w, http.StatusForbidden, why)
				return
			}
			if !jsonContentType(r) {
				writeErr(w, http.StatusUnsupportedMediaType,
					"write requests must be sent as Content-Type: application/json")
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// requireToken is guard for an endpoint that must not be reachable at all on a
// node with no token: one that handles secrets, where "the API is open" is not
// an acceptable default even on loopback.
func (s *Server) requireToken(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" {
			writeErr(w, http.StatusForbidden,
				"this endpoint handles key material and is disabled unless DNAS_API_TOKEN is set; "+
					"derive keys locally instead (dnas wallet addresses)")
			return
		}
		s.guard(h)(w, r)
	}
}

// ListenAndServe serves the API on addr, over TLS when certFile and keyFile are
// both given. It returns when the listener fails.
func (s *Server) ListenAndServe(addr, certFile, keyFile string) error {
	srv := s.HTTPServer(addr)
	if certFile != "" || keyFile != "" {
		if certFile == "" || keyFile == "" {
			return errors.New("-tls-cert and -tls-key must be given together")
		}
		return srv.ListenAndServeTLS(certFile, keyFile)
	}
	return srv.ListenAndServe()
}
