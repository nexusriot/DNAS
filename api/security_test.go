package api_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/api"
)

func TestBindIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8080": true,
		"localhost:8080": true,
		"[::1]:8080":     true,
		"127.0.0.2:1":    true,
		":8080":          false,
		"0.0.0.0:8080":   false,
		"[::]:8080":      false,
		"10.0.0.5:8080":  false,
		"node.lan:8080":  false,
	} {
		if got := api.BindIsLoopback(addr); got != want {
			t.Errorf("BindIsLoopback(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestCheckBindRefusesPublicWithoutToken(t *testing.T) {
	if err := api.CheckBind(":8080", false, false); !errors.Is(err, api.ErrInsecureBind) {
		t.Fatalf("public bind, no token: err = %v, want ErrInsecureBind", err)
	}
	if err := api.CheckBind(":8080", true, false); err != nil {
		t.Fatalf("public bind with a token: %v", err)
	}
	if err := api.CheckBind(":8080", false, true); err != nil {
		t.Fatalf("public bind with -insecure: %v", err)
	}
	if err := api.CheckBind(api.DefaultAPIAddr, false, false); err != nil {
		t.Fatalf("the default bind must be allowed: %v", err)
	}
}

// request sends method/path with the given headers and returns the status.
func request(t *testing.T, method, url, body string, hdr map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// A browser page cannot be allowed to spend the wallet: a text/plain POST
// (which needs no CORS preflight), a foreign Origin, and a cross-site fetch are
// all refused before the handler runs.
func TestWritesRefuseCrossSiteAndNonJSON(t *testing.T) {
	srv, _, _ := testServer(t)
	body := `{"on":false}`
	json := map[string]string{"Content-Type": "application/json"}
	if got := request(t, "POST", srv.URL+"/mine", body, json); got != http.StatusOK {
		t.Fatalf("a plain JSON POST = %d, want 200", got)
	}
	for name, hdr := range map[string]map[string]string{
		"text/plain (no preflight)": {"Content-Type": "text/plain"},
		"form-encoded":              {"Content-Type": "application/x-www-form-urlencoded"},
		"no content type":           {},
	} {
		if got := request(t, "POST", srv.URL+"/mine", body, hdr); got != http.StatusUnsupportedMediaType {
			t.Errorf("%s: POST = %d, want 415", name, got)
		}
	}
	for name, hdr := range map[string]map[string]string{
		"foreign Origin":       {"Content-Type": "application/json", "Origin": "http://evil.example"},
		"null Origin":          {"Content-Type": "application/json", "Origin": "null"},
		"Sec-Fetch cross-site": {"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"},
		"Sec-Fetch same-site":  {"Content-Type": "application/json", "Sec-Fetch-Site": "same-site"},
	} {
		if got := request(t, "POST", srv.URL+"/mine", body, hdr); got != http.StatusForbidden {
			t.Errorf("%s: POST = %d, want 403", name, got)
		}
	}
	// The explorer itself: same-origin, and its Origin is this node.
	same := map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin",
		"Origin": srv.URL}
	if got := request(t, "POST", srv.URL+"/mine", body, same); got != http.StatusOK {
		t.Errorf("same-origin POST = %d, want 200", got)
	}
	// Reads are not subject to the write rules.
	if got := request(t, "GET", srv.URL+"/info", "", map[string]string{"Origin": "http://evil.example"}); got != http.StatusOK {
		t.Errorf("cross-origin GET = %d, want 200 (the browser withholds the body without CORS)", got)
	}
}

// DNS rebinding: a request naming a host the node does not answer to is refused,
// reads included, unless the name was configured.
func TestHostHeaderIsChecked(t *testing.T) {
	srv, _, _ := testServer(t)
	for host, want := range map[string]int{
		"localhost:8080":         http.StatusOK,
		"127.0.0.1:8080":         http.StatusOK,
		"[::1]:8080":             http.StatusOK,
		"dnas.localhost":         http.StatusOK,
		"192.168.1.20:8080":      http.StatusOK, // an IP literal cannot be rebound
		"evil.example:8080":      http.StatusForbidden,
		"node.example.org":       http.StatusForbidden,
		"localhost.evil.example": http.StatusForbidden,
	} {
		if got := request(t, "GET", srv.URL+"/info", "", map[string]string{"Host": host}); got != want {
			t.Errorf("Host %s: GET /info = %d, want %d", host, got, want)
		}
	}
	named, _, _ := testServerWith(t, func(s *api.Server) { s.SetAllowedHosts([]string{"node.example.org"}) })
	srv = named
	if got := request(t, "GET", srv.URL+"/info", "", map[string]string{"Host": "node.example.org:8080"}); got != http.StatusOK {
		t.Errorf("a configured host = %d, want 200", got)
	}
	anyHost, _, _ := testServerWith(t, func(s *api.Server) { s.SetAllowedHosts([]string{"*"}) })
	srv = anyHost
	if got := request(t, "GET", srv.URL+"/info", "", map[string]string{"Host": "anything.example"}); got != http.StatusOK {
		t.Errorf(`with "*" every host = %d, want 200`, got)
	}
}
