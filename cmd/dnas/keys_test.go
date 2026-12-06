package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// withPrompt makes the terminal "available" and answers each prompt in turn.
func withPrompt(t *testing.T, answers ...string) *int {
	t.Helper()
	asked := 0
	oldAvail, oldRead := promptAvailable, readSecret
	promptAvailable = func() bool { return true }
	readSecret = func(string) (string, error) {
		if asked >= len(answers) {
			return "", errors.New("unexpected prompt")
		}
		asked++
		return answers[asked-1], nil
	}
	resetPassphraseCache()
	t.Cleanup(func() { promptAvailable, readSecret = oldAvail, oldRead; resetPassphraseCache() })
	return &asked
}

// encryptionOn undoes TestMain's opt-out for one test.
func encryptionOn(t *testing.T) {
	t.Setenv("DNAS_WALLET_PLAINTEXT", "")
	t.Setenv("DNAS_WALLET_PASSPHRASE", "")
	old := plaintextKeysFlag
	plaintextKeysFlag = false
	resetPassphraseCache()
	t.Cleanup(func() { plaintextKeysFlag = old; resetPassphraseCache() })
}

// With no passphrase and no terminal, creating a key file is refused rather
// than silently writing a plaintext seed.
func TestNewKeyFileRefusedWithoutPassphrase(t *testing.T) {
	encryptionOn(t)
	path := filepath.Join(t.TempDir(), "k.json")
	if _, _, err := openKeyFile(path); !errors.Is(err, errNeedPassphrase) {
		t.Fatalf("err = %v, want errNeedPassphrase", err)
	}
	// The explicit opt-outs.
	t.Setenv("DNAS_WALLET_PLAINTEXT", "1")
	if _, created, err := openKeyFile(path); err != nil || !created {
		t.Fatalf("with DNAS_WALLET_PLAINTEXT=1: created=%v err=%v", created, err)
	}
	if enc, _, _ := wallet.IsEncryptedFile(path); enc {
		t.Fatal("the opt-out still encrypted the file")
	}
	t.Setenv("DNAS_WALLET_PLAINTEXT", "")
	plaintextKeysFlag = true
	if _, created, err := openKeyFile(filepath.Join(t.TempDir(), "k2.json")); err != nil || !created {
		t.Fatalf("with -plaintext-wallet: created=%v err=%v", created, err)
	}
}

// From the environment, a new key file is encrypted.
func TestNewKeyFileEncryptedFromEnv(t *testing.T) {
	encryptionOn(t)
	t.Setenv("DNAS_WALLET_PASSPHRASE", "env-pass")
	path := filepath.Join(t.TempDir(), "k.json")
	w, created, err := openKeyFile(path)
	if err != nil || !created {
		t.Fatal(err)
	}
	if enc, _, _ := wallet.IsEncryptedFile(path); !enc {
		t.Fatal("a new key file with a passphrase set was written in the clear")
	}
	back, err := wallet.LoadEncrypted(path, "env-pass")
	if err != nil || back.Address() != w.Address() {
		t.Fatalf("reopen: %v", err)
	}
}

// On a terminal the passphrase is asked for — twice for a new file — and
// cached, so the node's wallet and identity cost one prompt between them.
func TestTerminalPromptForNewAndExistingKeys(t *testing.T) {
	encryptionOn(t)
	dir := t.TempDir()
	wpath, idpath := filepath.Join(dir, "wallet.json"), filepath.Join(dir, "nodekey.json")
	asked := withPrompt(t, "s3cret", "s3cret")
	pass, err := keyPassphrase(wpath, idpath)
	if err != nil || pass != "s3cret" || *asked != 2 {
		t.Fatalf("new files: pass=%q asked=%d err=%v", pass, *asked, err)
	}
	if _, _, err := openKeyFileWith(wpath, pass); err != nil {
		t.Fatal(err)
	}
	if again, _ := keyPassphrase(wpath); again != "s3cret" || *asked != 2 {
		t.Fatalf("second ask in one process prompted again (asked=%d)", *asked)
	}

	// A fresh process opening the now-encrypted file asks once.
	asked = withPrompt(t, "s3cret")
	w, err := loadKeyFile(wpath)
	if err != nil || *asked != 1 || w == nil {
		t.Fatalf("existing encrypted file: asked=%d err=%v", *asked, err)
	}

	// Mismatched confirmations are refused.
	withPrompt(t, "one", "two")
	if _, err := keyPassphrase(filepath.Join(dir, "other.json")); err == nil || !strings.Contains(err.Error(), "match") {
		t.Fatalf("mismatch: %v", err)
	}
}

// An existing PLAINTEXT key file keeps opening without a passphrase, and an
// encrypted file is not prompted for when there is no terminal: it says what to
// set instead.
func TestExistingFilesOpenAsWhatTheyAre(t *testing.T) {
	encryptionOn(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.json")
	w, _ := wallet.New()
	_ = w.Save(plain)
	if got, err := loadKeyFile(plain); err != nil || got.Address() != w.Address() {
		t.Fatalf("plaintext file: %v", err)
	}
	enc := filepath.Join(dir, "enc.json")
	_ = w.SaveEncrypted(enc, "pw")
	if _, err := loadKeyFile(enc); err == nil || !strings.Contains(err.Error(), "DNAS_WALLET_PASSPHRASE") {
		t.Fatalf("encrypted file with no passphrase and no terminal: %v", err)
	}
	// A passphrase set for some other file does not stop a plaintext one opening.
	t.Setenv("DNAS_WALLET_PASSPHRASE", "pw")
	if _, _, err := openKeyFile(plain); err != nil {
		t.Fatalf("plaintext file with a passphrase set: %v", err)
	}
	if _, _, err := openKeyFile(enc); err != nil {
		t.Fatalf("encrypted file with its passphrase: %v", err)
	}
}
