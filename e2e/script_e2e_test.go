//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// Script addresses end to end through `dnas script`: build a predicate, fund its
// address like any other, and spend from it with a locally assembled witness.
// Each shape is checked on both sides — the witness that satisfies it moves the
// coin, and the one that does not is refused before it ever reaches the node.
func TestScriptSpendEndToEnd(t *testing.T) {
	extra := append([]string{"-upgrades", "script:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "script", extra: extra})
	fundNode(t, n)

	newWallet(t, n.dir, "alice.json")
	newWallet(t, n.dir, "bob.json")
	alicePub := pubkeyOf(t, n.dir, "alice.json")
	bobPub := pubkeyOf(t, n.dir, "bob.json")
	dest := newWallet(t, n.dir, "dest.json")

	// newScript runs `script new` against the node (so the file records regtest)
	// and returns the address it printed.
	newScript := func(file string, args ...string) string {
		out := n.cli(append([]string{"script", "new", "-api", n.apiAddr, "-o", file}, args...)...)
		mustContain(t, out, "on regtest", "script new "+file)
		addr := scanScriptAddress(out)
		if addr == "" {
			t.Fatalf("script new printed no address:\n%s", out)
		}
		return addr
	}
	spend := func(file string, args ...string) cliResult {
		return n.cliAllowFail(append([]string{"script", "spend", "-api", n.apiAddr, "-in", file,
			"-to", dest}, args...)...)
	}

	// ---- hashlock: whoever knows the secret can spend ----
	lock := newScript("hashlock.json", "-type", "hashlock", "-secret", "open sesame")
	inspect := n.cli("script", "inspect", "-in", "hashlock.json")
	mustContain(t, inspect, "address "+lock, "script inspect")

	n.send(lock, 3*Coin, testFee)
	n.generate(1)
	if bal := n.balance(lock); bal != 3*Coin {
		t.Fatalf("hashlock address holds %d after funding, want %d", bal, 3*Coin)
	}

	if bad := spend("hashlock.json", "-amount", "1", "-preimage", "wrong guess"); bad.err == nil {
		t.Fatalf("a hashlock spend with the wrong preimage was accepted:\n%s", bad.out)
	}
	ok := spend("hashlock.json", "-amount", "1", "-preimage", "open sesame")
	if ok.err != nil {
		t.Fatalf("hashlock spend: %v\n%s", ok.err, ok.out)
	}
	mustContain(t, ok.out, "submitted", "hashlock spend")
	n.generate(1)
	if bal := n.balance(dest); bal != Coin {
		t.Fatalf("destination holds %d after the hashlock spend, want %d", bal, Coin)
	}

	// ---- 2-of-2 multisig: one signature is not enough ----
	ms := newScript("multisig.json", "-type", "multisig", "-threshold", "2",
		"-pubkeys", alicePub+","+bobPub)
	n.send(ms, 2*Coin, testFee)
	n.generate(1)
	if bad := spend("multisig.json", "-amount", "1", "-key", "alice.json"); bad.err == nil {
		t.Fatalf("a 2-of-2 spend with one signature was accepted:\n%s", bad.out)
	}
	if res := spend("multisig.json", "-amount", "1", "-key", "alice.json,bob.json"); res.err != nil {
		t.Fatalf("2-of-2 spend: %v\n%s", res.err, res.out)
	}
	n.generate(1)
	if bal := n.balance(dest); bal != 2*Coin {
		t.Fatalf("destination holds %d after the multisig spend, want %d", bal, 2*Coin)
	}

	// ---- timelock: alice's key, but not before the height ----
	unlock := n.height() + 4
	tl := newScript("timelock.json", "-type", "timelock", "-pubkey", alicePub, "-height", itoa(unlock))
	n.send(tl, 2*Coin, testFee)
	n.generate(1)
	if bad := spend("timelock.json", "-amount", "1", "-key", "bob.json"); bad.err == nil {
		t.Fatalf("a timelock spend signed by the wrong key was accepted:\n%s", bad.out)
	}
	early := spend("timelock.json", "-amount", "1", "-key", "alice.json")
	if early.err != nil {
		t.Fatalf("timelock spend: %v\n%s", early.err, early.out)
	}
	mustContain(t, early.out, "not spendable until block", "early timelock spend")
	for n.height()+1 < unlock {
		n.generate(1)
		if bal := n.balance(dest); bal != 2*Coin {
			t.Fatalf("timelocked spend was mined at height %d, before %d", n.height(), unlock)
		}
	}
	waitFor(t, syncTimeout, "the timelocked spend to confirm at its height", func() bool {
		n.generate(1)
		return n.balance(dest) == 3*Coin
	})
}

// scanScriptAddress pulls the address `script new` prints on its "address" line.
// Script addresses are not necessarily the 52-character wallet form, so this
// reads the labelled line rather than guessing by shape.
func scanScriptAddress(out string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "address" {
			return f[1]
		}
	}
	return ""
}
