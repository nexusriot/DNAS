// Package wallet handles key generation, address derivation and signing using
// Ed25519. An address is a short hash of the public key, so ownership of coins
// is provable only by whoever holds the matching private key.
package wallet

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// AddressPrefix is prepended to every address for easy recognition.
const AddressPrefix = "dnas"

// addressChecksumLen is the number of checksum bytes appended to an address so a
// typo'd address fails validation instead of silently sending coins into a hole.
const addressChecksumLen = 4

// addressBodyLen is how many bytes of hashed public key an address carries. It
// is the payload both spellings encode — the canonical hex one below and the
// bech32m one in bech32.go.
const addressBodyLen = 20

// Wallet holds an Ed25519 keypair.
type Wallet struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
}

// New generates a fresh random wallet.
func New() (*Wallet, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Wallet{priv: priv, pub: pub}, nil
}

// PublicKeyHex returns the hex-encoded public key.
func (w *Wallet) PublicKeyHex() string { return hex.EncodeToString(w.pub) }

// Address returns this wallet's address.
func (w *Wallet) Address() string { return AddressFromPubKey(w.pub) }

// Sign signs msg and returns the hex-encoded signature.
func (w *Wallet) Sign(msg []byte) string {
	return hex.EncodeToString(ed25519.Sign(w.priv, msg))
}

// AddressFromPubKey derives the address for a public key: the prefix followed by
// hex(body || checksum), where body is the first 20 bytes of sha256(pubkey) and
// checksum guards against typos.
func AddressFromPubKey(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	body := h[:20]
	payload := make([]byte, 0, 20+addressChecksumLen)
	payload = append(payload, body...)
	payload = append(payload, addressChecksum(body)...)
	return AddressPrefix + hex.EncodeToString(payload)
}

// addressChecksum returns the checksum bytes for an address body.
func addressChecksum(body []byte) []byte {
	h := sha256.Sum256(append([]byte(AddressPrefix), body...))
	return h[:addressChecksumLen]
}

// MaxMultisigKeys bounds N in an M-of-N multisig script. Two independent reasons
// make a bound mandatory rather than cosmetic:
//
//   - Verification cost. Matching signatures against members is inherently
//     O(signatures × keys) Ed25519 verifications, and that work is done by every
//     node that merely *relays* the transaction, before any fee is charged. Left
//     unbounded, one large transaction costs the whole network minutes of CPU for
//     free.
//   - Address uniqueness. The threshold is folded into the address as a single
//     byte (see below), so N above 255 would let two different thresholds hash to
//     the same address — a 1-of-N signer could then spend an M-of-N account.
//
// Bitcoin's bare CHECKMULTISIG limit is 20 for the same first reason.
const MaxMultisigKeys = 16

// MultisigAddress derives the address of an M-of-N multisig account from its
// threshold and the N member public keys (hex). The public keys are sorted so
// the address is independent of ordering; the same format/checksum as a normal
// address is used, so it validates and spends like any other address.
func MultisigAddress(threshold int, pubKeysHex []string) (string, error) {
	keys := make([][]byte, 0, len(pubKeysHex))
	for _, pk := range pubKeysHex {
		raw, err := hex.DecodeString(pk)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return "", errors.New("bad member public key")
		}
		keys = append(keys, raw)
	}
	return MultisigAddressRaw(threshold, keys)
}

// MultisigAddressRaw is MultisigAddress over raw 32-byte public keys. The keys
// are sorted by their bytes, which for lowercase hex is the order the text
// form sorted in, so the two spellings of one script derive one address.
func MultisigAddressRaw(threshold int, keys [][]byte) (string, error) {
	if len(keys) > MaxMultisigKeys {
		return "", fmt.Errorf("at most %d multisig members are allowed, got %d", MaxMultisigKeys, len(keys))
	}
	if threshold < 1 || threshold > len(keys) {
		return "", errors.New("threshold must be between 1 and the number of keys")
	}
	sorted := append([][]byte(nil), keys...)
	sort.Slice(sorted, func(i, j int) bool { return bytes.Compare(sorted[i], sorted[j]) < 0 })
	h := sha256.New()
	h.Write([]byte("dnas-multisig"))
	h.Write([]byte{byte(threshold)}) // unambiguous: threshold <= N <= MaxMultisigKeys
	for i, raw := range sorted {
		if len(raw) != ed25519.PublicKeySize {
			return "", errors.New("bad member public key")
		}
		if i > 0 && bytes.Equal(raw, sorted[i-1]) {
			return "", errors.New("duplicate member public key")
		}
		h.Write(raw)
	}
	body := h.Sum(nil)[:20]
	payload := make([]byte, 0, 20+addressChecksumLen)
	payload = append(payload, body...)
	payload = append(payload, addressChecksum(body)...)
	return AddressPrefix + hex.EncodeToString(payload), nil
}

// ValidateAddress reports whether addr is a well-formed DNAS address (correct
// prefix, length, and checksum). Callers validate user-supplied recipients with
// it so a mistyped address is rejected rather than burning coins.
func ValidateAddress(addr string) error {
	if !strings.HasPrefix(addr, AddressPrefix) {
		return errors.New("address must start with " + AddressPrefix)
	}
	raw, err := hex.DecodeString(addr[len(AddressPrefix):])
	if err != nil {
		return errors.New("address is not valid hex")
	}
	if len(raw) != addressBodyLen+addressChecksumLen {
		return errors.New("address has the wrong length")
	}
	body, sum := raw[:addressBodyLen], raw[addressBodyLen:]
	if !bytes.Equal(sum, addressChecksum(body)) {
		return errors.New("address checksum mismatch (typo?)")
	}
	return nil
}

// addressBody returns the 20-byte payload of a canonical address, after checking
// it. It is the seam the two spellings meet at: bech32.go re-encodes this, and
// addressFromBody puts one back.
func addressBody(addr string) ([]byte, error) {
	if err := ValidateAddress(addr); err != nil {
		return nil, err
	}
	raw, err := hex.DecodeString(addr[len(AddressPrefix):])
	if err != nil {
		return nil, err
	}
	return raw[:addressBodyLen], nil
}

// addressFromBody renders a 20-byte payload as a canonical address.
func addressFromBody(body []byte) string {
	payload := make([]byte, 0, addressBodyLen+addressChecksumLen)
	payload = append(payload, body...)
	payload = append(payload, addressChecksum(body)...)
	return AddressPrefix + hex.EncodeToString(payload)
}

// AddressFromPubKeyHex derives the address from a hex-encoded public key.
func AddressFromPubKeyHex(pubHex string) (string, error) {
	pub, err := hex.DecodeString(pubHex)
	if err != nil {
		return "", err
	}
	return AddressFromPubKeyRaw(pub)
}

// AddressFromPubKeyRaw derives the address from a raw 32-byte public key.
func AddressFromPubKeyRaw(pub []byte) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", errors.New("bad public key length")
	}
	return AddressFromPubKey(ed25519.PublicKey(pub)), nil
}

// Verify reports whether sigHex is a valid signature of msg by pubHex.
func Verify(pubHex, sigHex string, msg []byte) bool {
	pub, err := hex.DecodeString(pubHex)
	if err != nil {
		return false
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	return VerifyRaw(pub, sig, msg)
}

// VerifyRaw reports whether sig is a valid signature of msg by pub, both raw.
// It is what consensus calls: a transaction carries its keys and signatures as
// bytes, so verifying one costs no hex decoding.
func VerifyRaw(pub, sig, msg []byte) bool {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), msg, sig)
}

// SignRaw signs msg and returns the raw 64-byte signature.
func (w *Wallet) SignRaw(msg []byte) []byte { return ed25519.Sign(w.priv, msg) }

// PublicKey returns the raw 32-byte public key.
func (w *Wallet) PublicKey() []byte { return append([]byte(nil), w.pub...) }

// Seed returns the 32-byte Ed25519 seed. Callers that derive a related key
// (the X25519 form used to decrypt a confidential opening) need it; ordinary
// signing does not.
func (w *Wallet) Seed() []byte { return append([]byte(nil), w.priv.Seed()...) }

type walletFile struct {
	Seed    string `json:"seed"`    // hex of the 32-byte Ed25519 seed
	Address string `json:"address"` // informational only
}

// Wipe overwrites the private key in memory. Go gives no guarantee that no
// other copy exists (the GC may have moved it, a string may have held its hex),
// so this is damage limitation, not a promise: it shortens the time a key sits
// in a core dump or a swapped page. The wallet cannot sign afterwards.
func (w *Wallet) Wipe() {
	if w == nil {
		return
	}
	zero(w.priv)
}

// zero overwrites b.
func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// Save writes the wallet's seed to disk with owner-only permissions.
func (w *Wallet) Save(path string) error {
	seed := w.priv.Seed()
	defer zero(seed)
	wf := walletFile{Seed: hex.EncodeToString(seed), Address: w.Address()}
	data, err := json.MarshalIndent(wf, "", "  ")
	if err != nil {
		return err
	}
	defer zero(data)
	// Atomically, and always 0600: os.WriteFile truncates the only copy of a key
	// before writing it (a crash mid-write loses the wallet) and keeps an
	// existing file's looser mode.
	return writeFileAtomic(path, data, 0o600)
}

// Load reads a wallet previously written by Save.
func Load(path string) (*Wallet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parsePlain(data)
}

// ParseKeyFile opens a key file's CONTENTS, encrypted or not, without touching
// the disk — what a backup check needs to prove a bundled key opens without
// restoring it anywhere. An encrypted file needs its passphrase.
func ParseKeyFile(data []byte, passphrase string) (*Wallet, error) {
	if isEncryptedWalletFile(data) {
		if passphrase == "" {
			return nil, errors.New("this key file is encrypted; its passphrase is needed to open it")
		}
		return parseEncrypted(data, passphrase)
	}
	return parsePlain(append([]byte(nil), data...))
}

func parsePlain(data []byte) (*Wallet, error) {
	var wf walletFile
	if err := json.Unmarshal(data, &wf); err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(wf.Seed)
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		// The overwhelmingly likely cause is an ENCRYPTED file opened without a
		// passphrase: it parses as JSON, carries no seed, and the length check is
		// what notices. "bad seed length" sends the reader looking for a corrupt
		// file instead of at the environment variable they forgot to set.
		if isEncryptedWalletFile(data) {
			return nil, errors.New("this key file is encrypted; set DNAS_WALLET_PASSPHRASE to open it")
		}
		return nil, errors.New("bad seed length")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	zero(seed)
	zero(data)
	return &Wallet{priv: priv, pub: priv.Public().(ed25519.PublicKey)}, nil
}

// IsEncryptedFile reports whether the key file at path is passphrase-encrypted
// and, if so, how many KDF iterations it was written with — so a caller can
// tell whether to ask for a passphrase before trying, and can suggest
// re-encrypting a file written under an older, cheaper setting.
func IsEncryptedFile(path string) (encrypted bool, iterations int, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, 0, err
	}
	var probe encryptedWalletFile
	if json.Unmarshal(data, &probe) != nil || probe.Ciphertext == "" || probe.Salt == "" {
		return false, 0, nil
	}
	return true, probe.Iterations, nil
}

// isEncryptedWalletFile reports whether these bytes look like a file written by
// SaveEncrypted, so an unencrypted read can say what is actually wrong.
func isEncryptedWalletFile(data []byte) bool {
	var probe encryptedWalletFile
	if err := json.Unmarshal(data, &probe); err != nil {
		return false
	}
	return probe.Ciphertext != "" && probe.Salt != ""
}

// LoadOrCreate loads the wallet at path, creating and saving a new one if the
// file does not exist. The bool reports whether a new wallet was created.
func LoadOrCreate(path string) (*Wallet, bool, error) {
	if _, err := os.Stat(path); err == nil {
		w, err := Load(path)
		return w, false, err
	}
	w, err := New()
	if err != nil {
		return nil, false, err
	}
	if err := w.Save(path); err != nil {
		return nil, false, err
	}
	return w, true, nil
}

// KDFIterations is the PBKDF2-HMAC-SHA256 work factor new encrypted files are
// written with: OWASP's 2023 recommendation for that hash. It used to be
// 200,000, and files written then still open — the count is stored in each file
// and decryption uses it — but `dnas wallet passphrase` rewrites one under this.
//
// Why not argon2id: it is memory-hard, which PBKDF2 is not, and it is the better
// KDF. It also lives in golang.org/x/crypto, and every module in this workspace
// builds from the standard library alone — the reproducible-build check and the
// hermetic e2e image both depend on that. The `kdf` field in the file is what a
// later switch would key on, so it stays possible without breaking old files.
const KDFIterations = 600_000

// walletKDFIterations is what this build writes.
var walletKDFIterations = KDFIterations

// maxKDFIterations bounds what a file on disk may demand. The count is read
// from the file, so without a cap a crafted key file could make opening it take
// hours.
const maxKDFIterations = 10_000_000

type encryptedWalletFile struct {
	Version    int    `json:"version"`
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	Address    string `json:"address"` // informational only
}

func walletCipher(passphrase string, salt []byte, iterations int) (cipher.AEAD, error) {
	if iterations < 1 || iterations > maxKDFIterations {
		return nil, fmt.Errorf("unreasonable KDF iteration count %d in key file", iterations)
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, iterations, 32)
	if err != nil {
		return nil, err
	}
	defer zero(key) // the cipher keeps its own expanded schedule
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SaveEncrypted writes the wallet seed encrypted with a passphrase-derived key
// (PBKDF2-HMAC-SHA256 + AES-256-GCM), so a stolen key file is useless without
// the passphrase.
func (w *Wallet) SaveEncrypted(path, passphrase string) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	gcm, err := walletCipher(passphrase, salt, walletKDFIterations)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	seed := w.priv.Seed()
	ct := gcm.Seal(nil, nonce, seed, nil)
	zero(seed)
	ewf := encryptedWalletFile{
		Version:    1,
		KDF:        "pbkdf2-sha256",
		Iterations: walletKDFIterations,
		Salt:       hex.EncodeToString(salt),
		Nonce:      hex.EncodeToString(nonce),
		Ciphertext: hex.EncodeToString(ct),
		Address:    w.Address(),
	}
	data, err := json.MarshalIndent(ewf, "", "  ")
	if err != nil {
		return err
	}
	// Atomic for the same reason as Save — and it matters more here: `wallet
	// passphrase` re-encrypts the only copy in place.
	return writeFileAtomic(path, data, 0o600)
}

// LoadEncrypted reads a wallet written by SaveEncrypted, decrypting with the
// passphrase.
func LoadEncrypted(path, passphrase string) (*Wallet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseEncrypted(data, passphrase)
}

func parseEncrypted(data []byte, passphrase string) (*Wallet, error) {
	var ewf encryptedWalletFile
	if err := json.Unmarshal(data, &ewf); err != nil {
		return nil, err
	}
	salt, err := hex.DecodeString(ewf.Salt)
	if err != nil {
		return nil, err
	}
	nonce, err := hex.DecodeString(ewf.Nonce)
	if err != nil {
		return nil, err
	}
	ct, err := hex.DecodeString(ewf.Ciphertext)
	if err != nil {
		return nil, err
	}
	gcm, err := walletCipher(passphrase, salt, ewf.Iterations)
	if err != nil {
		return nil, err
	}
	// A nonce of the wrong length makes GCM panic rather than fail, and a key file
	// is input from disk that anything could have written.
	if len(nonce) != gcm.NonceSize() {
		return nil, errors.New("not an encrypted wallet file (bad nonce)")
	}
	seed, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, errors.New("cannot decrypt wallet (wrong passphrase or corrupt file)")
	}
	defer zero(seed)
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("bad seed length")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return &Wallet{priv: priv, pub: priv.Public().(ed25519.PublicKey)}, nil
}

// LoadOrCreateEncrypted behaves like LoadOrCreate but, when passphrase is
// non-empty, stores/reads the wallet encrypted at rest.
func LoadOrCreateEncrypted(path, passphrase string) (*Wallet, bool, error) {
	if passphrase == "" {
		return LoadOrCreate(path)
	}
	if _, err := os.Stat(path); err == nil {
		w, err := LoadEncrypted(path, passphrase)
		return w, false, err
	}
	w, err := New()
	if err != nil {
		return nil, false, err
	}
	if err := w.SaveEncrypted(path, passphrase); err != nil {
		return nil, false, err
	}
	return w, true, nil
}

// ScriptAddress derives the account address a script-authorization predicate
// controls: the same address format and checksum as every other kind, under
// its own domain tag so a script can never collide with a multisig, an HTLC or
// a vault that happens to hash the same bytes.
//
// It lives here rather than in core because every address derivation in this
// project does, and because the clients that must show a script address must
// be able to compute it without importing consensus.
func ScriptAddress(scriptHex string) (string, error) {
	raw, err := hex.DecodeString(scriptHex)
	if err != nil {
		return "", errors.New("script is not hex")
	}
	return ScriptAddressRaw(raw)
}

// ScriptAddressRaw is ScriptAddress over the predicate's raw bytes.
func ScriptAddressRaw(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty script")
	}
	h := sha256.New()
	h.Write([]byte("dnas-script-v1"))
	h.Write(raw)
	body := h.Sum(nil)[:20]
	payload := make([]byte, 0, 20+addressChecksumLen)
	payload = append(payload, body...)
	payload = append(payload, addressChecksum(body)...)
	return AddressPrefix + hex.EncodeToString(payload), nil
}
