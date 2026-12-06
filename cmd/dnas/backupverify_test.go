package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func TestBackupVerifyOpensEveryKeyAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	plain, _ := wallet.New()
	enc, _ := wallet.New()
	_ = plain.Save(filepath.Join(dir, "wallet.json"))
	_ = enc.SaveEncrypted(filepath.Join(dir, "nodekey.json"), "kp")
	_ = os.WriteFile(filepath.Join(dir, "escrow.json"), []byte(`{"version":1}`), 0o600)

	bundle, err := collectBackup(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadDir(dir)

	checks := verifyBundle(bundle, "kp")
	if len(checks) != 3 {
		t.Fatalf("got %d checks, want 3: %+v", len(checks), checks)
	}
	for _, c := range checks {
		if c.Problem {
			t.Errorf("%s flagged: %s", c.Name, c.Detail)
		}
	}
	joined := ""
	for _, c := range checks {
		joined += c.Name + ": " + c.Detail + "\n"
	}
	if !strings.Contains(joined, plain.Address()) || !strings.Contains(joined, enc.Address()) {
		t.Fatalf("verify did not derive both addresses:\n%s", joined)
	}

	// A wrong wallet passphrase, a corrupt key and a path-traversing name are
	// each a problem.
	if c := verifyBundle(bundle, "wrong"); !hasProblem(c, "nodekey.json") {
		t.Error("a key that does not open with the given passphrase was not flagged")
	}
	bundle.Files["broken.json"] = `{"seed":"zz"}`
	bundle.Files["../evil"] = "x"
	c := verifyBundle(bundle, "kp")
	if !hasProblem(c, "broken.json") || !hasProblem(c, "../evil") {
		t.Errorf("corrupt or unsafe entries not flagged: %+v", c)
	}

	after, _ := os.ReadDir(dir)
	if len(after) != len(before) {
		t.Fatal("verify wrote into the directory")
	}
}

func hasProblem(cs []bundleCheck, name string) bool {
	for _, c := range cs {
		if c.Name == name {
			return c.Problem
		}
	}
	return false
}
