package api

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/node"
)

// The hosted faucet: a second, public listener (-faucetlisten) that serves the
// faucet and nothing else.
//
// The main API cannot simply be made public for this. It carries the node's
// wallet — /send, /wallet/*, /mine — and on a public bind it needs a token, which
// a stranger asking for testnet coin does not have and must not be given. So the
// faucet gets its own listener with its own route table, built here and not
// from routes(): there is no way for an endpoint to appear on it by being added
// to the main API. It serves:
//
//	GET  /                  a self-contained page that solves the proof of work
//	                        in the browser and posts the claim
//	GET  /faucet/challenge  a proof-of-work challenge
//	POST /faucet            a claim {address, challenge, nonce}
//	GET  /info              network, height, peers and the faucet's terms
//
// It works with no token whatever the main API's token is — the faucet's
// limits (node/faucet.go) are what protect it — and it applies the same body
// limit, JSON content-type and cross-site rules, and per-client rate limit, as
// the main API. It has no Host check: that defends the wallet against DNS
// rebinding, and nothing behind this listener is worth rebinding to.

//go:embed faucet.html
var faucetHTML []byte

// ErrFaucetListenNotAllowed is returned for -faucetlisten on a network with no
// faucet (mainnet), or on a node that was not started with -faucet.
var ErrFaucetListenNotAllowed = errors.New("-faucetlisten needs -faucet on a network that allows one (testnet or regtest)")

// FaucetSite is the public faucet listener's handler set.
type FaucetSite struct {
	node    *node.Node
	limiter *limiter
}

// NewFaucetSite builds the hosted faucet for n, refusing when the node has no
// faucet to offer.
func NewFaucetSite(n *node.Node) (*FaucetSite, error) {
	if !core.Network().Faucet || !n.FaucetEnabled() {
		return nil, ErrFaucetListenNotAllowed
	}
	return &FaucetSite{node: n, limiter: newLimiter(DefaultAPIRate, DefaultAPIBurst)}, nil
}

// Handler is the faucet site's routing: four paths, everything else 404.
func (f *FaucetSite) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", f.page)
	mux.HandleFunc("/faucet/challenge", f.challenge)
	mux.HandleFunc("/faucet", f.claim)
	mux.HandleFunc("/info", f.info)
	return f.limit(f.protect(mux))
}

// HTTPServer wraps Handler with the same timeouts as the main API.
func (f *FaucetSite) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           f.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
}

// limit is the per-client token bucket, as on the main API.
func (f *FaucetSite) limit(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := f.limiter.allowN(clientKey(r), 1); !ok {
			w.Header().Set("Retry-After", retryAfterSeconds(wait))
			writeErr(w, http.StatusTooManyRequests, "rate limit exceeded; slow down")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// protect applies the main API's write rules (same-origin, JSON body) and the
// response headers a public page should carry.
func (f *FaucetSite) protect(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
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

func (f *FaucetSite) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		writeErr(w, http.StatusNotFound, "not found (this listener serves only the faucet)")
		return
	}
	if !safeMethod(r.Method) {
		writeErr(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
			"connect-src 'self'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
	_, _ = w.Write(faucetHTML)
}

func (f *FaucetSite) challenge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, f.node.NewFaucetChallenge())
}

func (f *FaucetSite) claim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var req faucetRequest
	if err := decodeBody(w, r, maxControlBody, &req); err != nil {
		return
	}
	tx, err := f.node.FaucetRequest(node.FaucetClaim{
		Address: req.Address, Requester: clientIP(r),
		Challenge: req.Challenge, Nonce: req.Nonce,
	})
	if err != nil {
		var wait *node.FaucetWaitError
		if errors.As(err, &wait) {
			w.Header().Set("Retry-After", retryAfterSeconds(wait.Wait))
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, FaucetResponse{
		Hash: tx.Hash(), To: tx.To, Amount: tx.Amount,
		AmountFmt: core.FormatAmount(tx.Amount), Cooldown: f.node.FaucetCooldown().String(),
	})
}

func (f *FaucetSite) info(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	budget := "unlimited"
	if left := f.node.FaucetBudgetLeft(); left != node.FaucetUnlimited {
		budget = fmt.Sprintf("%s of %s per hour", core.FormatAmount(left), core.FormatAmount(f.node.FaucetBudget()))
	}
	writeJSON(w, http.StatusOK, FaucetInfoResponse{
		Network:       core.NetworkName(),
		Height:        f.node.Chain().Height(),
		Peers:         len(f.node.PeerAddrs()),
		Enabled:       f.node.FaucetEnabled(),
		Amount:        f.node.FaucetAmount(),
		AmountFmt:     core.FormatAmount(f.node.FaucetAmount()),
		Cooldown:      f.node.FaucetCooldown().String(),
		PoWBits:       f.node.FaucetPoWBits(),
		BudgetLeftFmt: budget,
	})
}

// faucetBits is the proof of work /info advertises: zero when there is no faucet.
func faucetBits(n *node.Node) int {
	if !n.FaucetEnabled() {
		return 0
	}
	return n.FaucetPoWBits()
}
