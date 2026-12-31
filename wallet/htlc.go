package wallet

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
)

// HTLCAddress derives the address of a hash-time-locked contract (HTLC) account
// from its parameters. Like a multisig address, it is a deterministic hash of
// the script bound into the standard address format (prefix + body + checksum),
// so it is funded and referenced like any ordinary address.
//
//   - hashHex     is the hex of sha256(preimage); the recipient claims by
//     revealing a preimage that hashes to it.
//   - recipientHex is the public key allowed to claim with the preimage.
//   - senderHex    is the public key allowed to reclaim (refund) after timeout.
//   - timeout      is the block height at or after which the refund path opens.
//
// Because every parameter is folded into the address, an on-chain spend can be
// checked to originate from exactly this contract (see Transaction.verifyHTLC).
func HTLCAddress(hashHex, recipientHex, senderHex string, timeout uint64) (string, error) {
	hash, err := hex.DecodeString(hashHex)
	if err != nil || len(hash) != sha256.Size {
		return "", errors.New("htlc hash must be 32-byte hex (sha256 of the preimage)")
	}
	rec, err := hex.DecodeString(recipientHex)
	if err != nil || len(rec) != ed25519.PublicKeySize {
		return "", errors.New("bad recipient public key")
	}
	snd, err := hex.DecodeString(senderHex)
	if err != nil || len(snd) != ed25519.PublicKeySize {
		return "", errors.New("bad sender public key")
	}
	return HTLCAddressRaw(hash, rec, snd, timeout)
}

// HTLCAddressRaw is HTLCAddress over raw bytes.
func HTLCAddressRaw(hash, rec, snd []byte, timeout uint64) (string, error) {
	return HTLCAddressDelayRaw(hash, rec, snd, timeout, 0)
}

// HTLCDelayAddress is HTLCAddress for a relative timelock: the refund path
// opens `delay` blocks after the contract is funded, not at an absolute height.
// Delay 0 is exactly HTLCAddress, so existing contracts keep their addresses.
func HTLCDelayAddress(hashHex, recipientHex, senderHex string, delay uint64) (string, error) {
	hash, err := hex.DecodeString(hashHex)
	if err != nil || len(hash) != sha256.Size {
		return "", errors.New("htlc hash must be 32-byte hex (sha256 of the preimage)")
	}
	rec, err := hex.DecodeString(recipientHex)
	if err != nil || len(rec) != ed25519.PublicKeySize {
		return "", errors.New("bad recipient public key")
	}
	snd, err := hex.DecodeString(senderHex)
	if err != nil || len(snd) != ed25519.PublicKeySize {
		return "", errors.New("bad sender public key")
	}
	return HTLCAddressDelayRaw(hash, rec, snd, 0, delay)
}

// HTLCAddressDelayRaw is HTLCAddressRaw with an optional relative delay.
// A zero delay hashes exactly as HTLCAddressRaw always did. A non-zero delay
// uses a distinct domain tag and binds the delay, so a relative contract
// cannot be spent as an absolute one with the same other parameters.
func HTLCAddressDelayRaw(hash, rec, snd []byte, timeout, delay uint64) (string, error) {
	if len(hash) != sha256.Size {
		return "", errors.New("htlc hash must be 32-byte hex (sha256 of the preimage)")
	}
	if len(rec) != ed25519.PublicKeySize {
		return "", errors.New("bad recipient public key")
	}
	if len(snd) != ed25519.PublicKeySize {
		return "", errors.New("bad sender public key")
	}
	h := sha256.New()
	if delay == 0 {
		h.Write([]byte("dnas-htlc"))
	} else {
		h.Write([]byte("dnas-htlc-csv"))
	}
	h.Write(hash)
	h.Write(rec)
	h.Write(snd)
	var tb [8]byte
	binary.BigEndian.PutUint64(tb[:], timeout)
	h.Write(tb[:])
	if delay != 0 {
		binary.BigEndian.PutUint64(tb[:], delay)
		h.Write(tb[:])
	}
	body := h.Sum(nil)[:20]
	payload := make([]byte, 0, 20+addressChecksumLen)
	payload = append(payload, body...)
	payload = append(payload, addressChecksum(body)...)
	return AddressPrefix + hex.EncodeToString(payload), nil
}
