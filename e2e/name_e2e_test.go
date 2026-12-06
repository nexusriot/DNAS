//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// The name service end to end: register, resolve (PROVEN against a verified
// header, which is the default), transfer, renew and release, through `dnas
// name` — plus the proof endpoint a light client relies on, for a held name and
// for one nobody holds.
func TestNameServiceLifecycle(t *testing.T) {
	extra := append([]string{"-upgrades", "nameservice:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "names", extra: extra})
	fundNode(t, n)

	alice := newWallet(t, n.dir, "alice.json")
	bob := newWallet(t, n.dir, "bob.json")
	n.send(alice, 5*Coin, testFee)
	n.send(bob, 5*Coin, testFee)
	n.generate(1)

	name := "alice-e2e"
	nameCLI := func(args ...string) string {
		return n.cli(append([]string{"name"}, append(args, "-api", n.apiAddr)...)...)
	}
	// The name comes first; flags after it. `name resolve` proves by default.
	resolve := func(nm string) string { return nameCLI("resolve", nm) }

	// Before anything is registered, the chain PROVES the name absent rather than
	// the node merely failing to find it.
	before := resolve(name)
	mustContain(t, before, "UNREGISTERED", "resolve before register")
	mustContain(t, before, "PROVEN", "resolve before register")

	reg := n.cli("name", "register", name, "-key", "alice.json", "-api", n.apiAddr)
	mustContain(t, reg, "submitted register", "name register")
	n.generate(1)

	held := resolve(name)
	mustContain(t, held, name+" resolves to "+alice, "resolve after register")
	mustContain(t, held, "PROVEN", "resolve after register")
	mustContain(t, nameCLI("list"), alice, "name list")

	// The proof endpoint itself: about the name's own state key, and present.
	var proof struct {
		Address string `json:"address"`
		Account struct {
			Owner   string `json:"owner"`
			Expires uint64 `json:"expires"`
		} `json:"account"`
	}
	n.getJSON("/nameproof/"+name, &proof)
	if proof.Account.Owner != alice {
		t.Fatalf("/nameproof owner = %q, want %q", proof.Account.Owner, alice)
	}
	if proof.Account.Expires <= n.height() {
		t.Fatalf("/nameproof expiry %d is not in the future (height %d)", proof.Account.Expires, n.height())
	}

	// Somebody who does not hold the name cannot move it. Today the node admits
	// such a transfer to its mempool and then never mines it (block validation
	// checks ownership; admission does not), so what is asserted is the part
	// that matters — it never takes effect — whether it is refused at submit or
	// left pending. A separate wallet makes the attempt, because a pending
	// transaction holds its sender's nonce.
	stranger := newWallet(t, n.dir, "stranger.json")
	n.send(stranger, Coin, testFee)
	n.generate(1)
	steal := n.cliAllowFail("name", "transfer", name, "-to", stranger, "-key", "stranger.json", "-api", n.apiAddr)
	n.generate(2)
	if out := resolve(name); !strings.Contains(out, "resolves to "+alice) {
		t.Fatalf("a stranger's transfer of the name took effect:\n%s\nresolve now says:\n%s", steal.out, out)
	}

	// Renewal extends the lease.
	expiry := proof.Account.Expires
	mustContain(t, n.cli("name", "renew", name, "-key", "alice.json", "-api", n.apiAddr),
		"submitted renew", "name renew")
	n.generate(1)
	n.getJSON("/nameproof/"+name, &proof)
	if proof.Account.Expires <= expiry {
		t.Fatalf("renew left the lease at %d (was %d)", proof.Account.Expires, expiry)
	}

	// The owner transfers it; it now resolves to the new owner.
	mustContain(t, n.cli("name", "transfer", name, "-to", bob, "-key", "alice.json", "-api", n.apiAddr),
		"submitted transfer", "name transfer")
	n.generate(1)
	mustContain(t, resolve(name), name+" resolves to "+bob, "resolve after transfer")

	// The new owner releases it; it is proven unregistered again.
	mustContain(t, n.cli("name", "release", name, "-key", "bob.json", "-api", n.apiAddr),
		"submitted release", "name release")
	n.generate(1)
	mustContain(t, resolve(name), "UNREGISTERED", "resolve after release")
	if out := nameCLI("list"); strings.Contains(out, name) {
		t.Fatalf("a released name is still listed:\n%s", out)
	}
}
