package wallet

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// New files are written under the current work factor.
func TestSaveEncryptedUsesCurrentKDF(t *testing.T) {
	w, _ := New()
	path := filepath.Join(t.TempDir(), "k.json")
	if err := w.SaveEncrypted(path, "pw"); err != nil {
		t.Fatal(err)
	}
	enc, iters, err := IsEncryptedFile(path)
	if err != nil || !enc {
		t.Fatalf("IsEncryptedFile = %v, %v", enc, err)
	}
	if iters != KDFIterations || KDFIterations < 600_000 {
		t.Fatalf("written with %d iterations, want %d (>= 600k)", iters, KDFIterations)
	}
	back, err := LoadEncrypted(path, "pw")
	if err != nil || back.Address() != w.Address() {
		t.Fatalf("round trip: %v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

// writeLegacy writes an encrypted file the way the 200k-iteration build did.
func writeLegacy(t *testing.T, w *Wallet, path, pass string, iterations int) {
	t.Helper()
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	gcm, err := walletCipher(pass, salt, iterations)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	data, _ := json.Marshal(encryptedWalletFile{
		Version: 1, KDF: "pbkdf2-sha256", Iterations: iterations,
		Salt: hex.EncodeToString(salt), Nonce: hex.EncodeToString(nonce),
		Ciphertext: hex.EncodeToString(gcm.Seal(nil, nonce, w.priv.Seed(), nil)),
		Address:    w.Address(),
	})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A file written under the old 200k setting still opens: the count is read
// from the file, not assumed.
func TestLegacyKDFStillDecrypts(t *testing.T) {
	w, _ := New()
	path := filepath.Join(t.TempDir(), "old.json")
	writeLegacy(t, w, path, "pw", 200_000)
	back, err := LoadEncrypted(path, "pw")
	if err != nil || back.Address() != w.Address() {
		t.Fatalf("legacy file: %v", err)
	}
	if _, iters, _ := IsEncryptedFile(path); iters != 200_000 {
		t.Fatalf("iterations = %d", iters)
	}
}

// A crafted file cannot make opening it take hours.
func TestKDFIterationCountIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evil.json")
	data, _ := json.Marshal(encryptedWalletFile{
		Version: 1, KDF: "pbkdf2-sha256", Iterations: 2_000_000_000,
		Salt: "00", Nonce: "00", Ciphertext: "00",
	})
	_ = os.WriteFile(path, data, 0o600)
	if _, err := LoadEncrypted(path, "pw"); err == nil || !strings.Contains(err.Error(), "iteration") {
		t.Fatalf("err = %v, want an iteration-count refusal", err)
	}
}

func TestWipe(t *testing.T) {
	w, _ := New()
	w.Wipe()
	for _, b := range w.priv {
		if b != 0 {
			t.Fatal("private key not zeroed")
		}
	}
	_, hd, _ := NewHD(128, "")
	hd.Wipe()
	for _, b := range hd.seed {
		if b != 0 {
			t.Fatal("HD seed not zeroed")
		}
	}
	var nilW *Wallet
	nilW.Wipe() // must not panic
}

func TestIsEncryptedFilePlaintext(t *testing.T) {
	w, _ := New()
	path := filepath.Join(t.TempDir(), "p.json")
	_ = w.Save(path)
	if enc, _, err := IsEncryptedFile(path); enc || err != nil {
		t.Fatalf("plaintext file reported encrypted=%v err=%v", enc, err)
	}
}
