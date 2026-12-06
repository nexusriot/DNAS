package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/nexusriot/DNAS/wallet"
)

// How a key file's passphrase is found, and why new key files are encrypted.
//
// A key file used to be written in the clear unless DNAS_WALLET_PASSPHRASE
// happened to be set, so the default — the thing every quickstart produced —
// was a plaintext seed on disk. Now:
//
//   - The passphrase comes from DNAS_WALLET_PASSPHRASE when set (scripts,
//     services), and otherwise is ASKED FOR on the terminal with echo off.
//   - A NEW key file is encrypted. With no passphrase available and no terminal
//     to ask on, creating one is refused — unless the operator opts out
//     explicitly with DNAS_WALLET_PLAINTEXT=1 or -plaintext-wallet (a throwaway
//     regtest node, a test harness).
//   - An EXISTING plaintext file still opens without a passphrase, and an
//     encrypted one written under the old 200k-round KDF still decrypts;
//     `dnas wallet passphrase` re-encrypts either under the current settings.

// plaintextKeysFlag is set by -plaintext-wallet (node) and -plaintext (wallet).
var plaintextKeysFlag bool

// plaintextKeysAllowed reports whether new key files may be written unencrypted.
func plaintextKeysAllowed() bool {
	if plaintextKeysFlag {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DNAS_WALLET_PLAINTEXT"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// promptAvailable reports whether there is a person to ask. A variable so the
// tests can say "no" whatever terminal `go test` happens to have been run from.
var promptAvailable = stdinIsTTY

// readSecret reads one line from the terminal with echo off.
var readSecret = func(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	fd := os.Stdin.Fd()
	var old syscall.Termios
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&old))); e == 0 {
		quiet := old
		quiet.Lflag &^= syscall.ECHO
		syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCSETS, uintptr(unsafe.Pointer(&quiet)))
		defer syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCSETS, uintptr(unsafe.Pointer(&old)))
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	fmt.Fprintln(os.Stderr)
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// The passphrase is asked for at most once per process: a command that opens
// a wallet and a node identity should not ask twice for the same thing.
var (
	passMu     sync.Mutex
	passCached string
	passAsked  bool
)

// resetPassphraseCache is for tests.
func resetPassphraseCache() {
	passMu.Lock()
	passCached, passAsked = "", false
	passMu.Unlock()
}

// errNeedPassphrase explains the refusal to create a plaintext key file.
var errNeedPassphrase = errors.New("refusing to create an UNENCRYPTED key file: set DNAS_WALLET_PASSPHRASE, " +
	"run in a terminal to be asked for one, or opt out explicitly with DNAS_WALLET_PLAINTEXT=1 " +
	"(-plaintext-wallet on `dnas node`, -plaintext on `dnas wallet`)")

// keyPassphrase finds the passphrase for the given key files: those that exist
// are opened with it, those that do not will be created with it. It returns ""
// when every file can be handled without one.
func keyPassphrase(paths ...string) (string, error) {
	if env := walletPassphrase(); env != "" {
		return env, nil
	}
	var encrypted, missing []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		enc, _, err := wallet.IsEncryptedFile(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
			missing = append(missing, p)
		case err != nil:
			return "", err
		case enc:
			encrypted = append(encrypted, p)
		}
	}
	if len(encrypted) == 0 && (len(missing) == 0 || plaintextKeysAllowed()) {
		return "", nil
	}

	passMu.Lock()
	defer passMu.Unlock()
	if passAsked {
		return passCached, nil
	}
	if !promptAvailable() {
		if len(encrypted) > 0 {
			return "", fmt.Errorf("%s is encrypted: set DNAS_WALLET_PASSPHRASE (no terminal to ask on)", encrypted[0])
		}
		return "", fmt.Errorf("%s: %w", missing[0], errNeedPassphrase)
	}
	var pass string
	var err error
	if len(encrypted) > 0 {
		pass, err = readSecret(fmt.Sprintf("passphrase for %s: ", strings.Join(encrypted, ", ")))
	} else {
		pass, err = promptNewPassphrase(fmt.Sprintf("new passphrase to encrypt %s", strings.Join(missing, ", ")))
	}
	if err != nil {
		return "", err
	}
	passCached, passAsked = pass, true
	return pass, nil
}

// promptNewPassphrase asks twice, and refuses an empty answer.
func promptNewPassphrase(what string) (string, error) {
	first, err := readSecret(what + ": ")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(first) == "" {
		return "", errors.New("an empty passphrase is not encryption (opt out explicitly with DNAS_WALLET_PLAINTEXT=1)")
	}
	second, err := readSecret("again: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the two passphrases do not match")
	}
	return first, nil
}

// openKeyFile opens the key file at path, creating it (encrypted, by the rules
// above) if it does not exist. The bool reports whether it was created.
func openKeyFile(path string) (*wallet.Wallet, bool, error) {
	pass, err := keyPassphrase(path)
	if err != nil {
		return nil, false, err
	}
	return openKeyFileWith(path, pass)
}

// openKeyFileWith is openKeyFile with the passphrase already resolved. An
// existing file is opened according to what it IS, so a plaintext file still
// opens when a passphrase happens to be set for another one.
func openKeyFileWith(path, pass string) (*wallet.Wallet, bool, error) {
	enc, iters, err := wallet.IsEncryptedFile(path)
	if errors.Is(err, os.ErrNotExist) {
		w, err := wallet.New()
		if err != nil {
			return nil, false, err
		}
		if pass == "" {
			err = w.Save(path)
		} else {
			err = w.SaveEncrypted(path, pass)
		}
		if err != nil {
			return nil, false, err
		}
		return w, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !enc {
		w, err := wallet.Load(path)
		return w, false, err
	}
	if pass == "" {
		return nil, false, fmt.Errorf("%s is encrypted: set DNAS_WALLET_PASSPHRASE", path)
	}
	w, err := wallet.LoadEncrypted(path, pass)
	if err == nil && iters < wallet.KDFIterations {
		fmt.Fprintf(os.Stderr, "note: %s uses an older, cheaper key derivation (%d rounds); "+
			"`dnas wallet passphrase -o %s` re-encrypts it under %d\n", path, iters, path, wallet.KDFIterations)
	}
	return w, false, err
}

// loadKeyFile opens an existing key file, asking for its passphrase if needed.
func loadKeyFile(path string) (*wallet.Wallet, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	w, _, err := openKeyFile(path)
	return w, err
}
