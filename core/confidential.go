package core

import (
	"errors"
	"fmt"

	"github.com/nexusriot/DNAS/wallet"
)

// Confidential amounts and stealth addresses (UpgradeConfidential).
//
// A stealth payment is an ordinary transfer whose recipient is a one-time
// address. The ephemeral key on the transaction is how the recipient
// recognises it; the amount stays public.
//
// A confidential balance is a Pedersen commitment in the account state. The
// chain can add and subtract commitments, and a range proof stops a negative
// value from minting, but it cannot see the number. Shield moves public coin
// into a commitment; a confidential transfer moves a commitment to another
// account; unshield opens part of a commitment back into public coin. Fees
// are always public, because a miner cannot be paid in a value nobody can read.
//
// The total shielded is kept on a reserved state key so supply conservation
// still adds up: transparent balances plus the pool equal minted minus burned.

const (
	ConfShield   = "shield"
	ConfTransfer = "transfer"
	ConfUnshield = "unshield"

	confPoolKey = "\x00conf:pool"

	rangeProofLen = 64*32 + 64*160 + 64
	openProofLen  = 64
)

// ConfidentialOp is the confidential half of a transaction.
type ConfidentialOp struct {
	Kind   string   `json:"kind"`
	Commit HexBytes `json:"commit,omitempty"` // output (transfer) or shielded commitment
	Change HexBytes `json:"change,omitempty"` // sender's remaining commitment
	Proof  HexBytes `json:"proof,omitempty"`
	Cipher HexBytes `json:"cipher,omitempty"` // encrypted opening for the recipient
	ToPub  HexBytes `json:"to_pub,omitempty"` // recipient Ed25519 key, for a transfer
}

func (t Transaction) IsConfidential() bool { return t.Confidential != nil }

func checkConfidentialShape(tx Transaction) error {
	if len(tx.Stealth) != 0 && len(tx.Stealth) != 32 {
		return errors.New("stealth ephemeral key must be 32 bytes")
	}
	if tx.Confidential == nil {
		return nil
	}
	if tx.Issue != nil || tx.AssetOp != nil || tx.AssetID != "" || tx.Name != nil || len(tx.Outputs) > 0 {
		return errors.New("a confidential operation cannot also move assets or names")
	}
	op := tx.Confidential
	if len(op.Commit) != 32 {
		return errors.New("confidential commitment must be 32 bytes")
	}
	switch op.Kind {
	case ConfShield:
		if tx.To != "" || tx.Amount == 0 {
			return errors.New("a shield names no recipient and must move a public amount")
		}
		if len(op.Proof) != rangeProofLen+openProofLen {
			return errors.New("shield proof has the wrong length")
		}
	case ConfTransfer:
		if tx.To == "" || tx.Amount != 0 {
			return errors.New("a confidential transfer names a recipient and carries no public amount")
		}
		if len(op.Change) != 32 {
			return errors.New("confidential change commitment must be 32 bytes")
		}
		if len(op.Proof) != 2*rangeProofLen {
			return errors.New("confidential transfer proof has the wrong length")
		}
		if len(tx.Stealth) == 0 {
			if len(op.ToPub) != 32 {
				return errors.New("confidential transfer needs the recipient public key")
			}
			addr, err := wallet.AddressFromPubKeyRaw(op.ToPub)
			if err != nil || addr != tx.To {
				return errors.New("confidential recipient key does not match the address")
			}
		}
	case ConfUnshield:
		if tx.To != "" || tx.Amount == 0 {
			return errors.New("an unshield names no recipient and must release a public amount")
		}
		if len(op.Change) != 32 {
			return errors.New("unshield change commitment must be 32 bytes")
		}
		if len(op.Proof) != rangeProofLen+openProofLen {
			return errors.New("unshield proof has the wrong length")
		}
	default:
		return fmt.Errorf("unknown confidential operation %q", op.Kind)
	}
	return nil
}

func applyConfidential(state StateDB, tx Transaction, height, reserve, payerReserve uint64, set func(string, Account)) error {
	if err := checkConfidentialShape(tx); err != nil {
		return err
	}
	op := tx.Confidential
	switch op.Kind {
	case ConfShield:
		if err := wallet.VerifyRange(op.Commit, op.Proof[:rangeProofLen]); err != nil {
			return fmt.Errorf("shield range proof: %w", err)
		}
		if err := wallet.VerifyOpen(op.Commit, tx.Amount, op.Proof[rangeProofLen:]); err != nil {
			return fmt.Errorf("shield opening: %w", err)
		}
	case ConfTransfer:
		if err := wallet.VerifyRange(op.Commit, op.Proof[:rangeProofLen]); err != nil {
			return fmt.Errorf("transfer range proof: %w", err)
		}
		if err := wallet.VerifyRange(op.Change, op.Proof[rangeProofLen:]); err != nil {
			return fmt.Errorf("change range proof: %w", err)
		}
	case ConfUnshield:
		if err := wallet.VerifyRange(op.Change, op.Proof[:rangeProofLen]); err != nil {
			return fmt.Errorf("unshield change range proof: %w", err)
		}
		sender := state.Get(tx.From)
		if len(sender.ConfCommit) != 32 {
			return errors.New("unshield: sender has no confidential balance")
		}
		opened, err := wallet.SubCommit(sender.ConfCommit, op.Change)
		if err != nil {
			return err
		}
		if err := wallet.VerifyOpen(opened, tx.Amount, op.Proof[rangeProofLen:]); err != nil {
			return fmt.Errorf("unshield opening: %w", err)
		}
	}

	sender := state.Get(tx.From)
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("bad nonce for %s: got %d, want %d", tx.From, tx.Nonce, sender.Nonce)
	}
	fee := senderFee(tx)
	debit := fee
	if op.Kind == ConfShield {
		debit = tx.Amount + fee
		if debit < tx.Amount {
			return errors.New("amount+fee overflow")
		}
	}
	need := debit + reserve
	if need < debit {
		return errors.New("fee+reserve overflow")
	}
	if sender.Balance < need {
		return fmt.Errorf("insufficient spendable balance for %s: have %d, need %d (%d immature)", tx.From, sender.Balance, debit, reserve)
	}
	prev := sender.Balance
	sender.Balance -= debit
	sender.Nonce++
	noteDebit(&sender)

	pool := state.Get(confPoolKey)
	switch op.Kind {
	case ConfShield:
		next, err := addConf(sender.ConfCommit, op.Commit)
		if err != nil {
			return err
		}
		sender.ConfCommit = next
		if pool.Balance+tx.Amount < pool.Balance {
			return errors.New("confidential pool overflow")
		}
		pool.Balance += tx.Amount
		set(confPoolKey, pool)
	case ConfTransfer:
		if len(sender.ConfCommit) != 32 {
			return errors.New("confidential transfer: sender has no confidential balance")
		}
		sum, err := wallet.AddCommit(op.Change, op.Commit)
		if err != nil {
			return err
		}
		if !sumEqual(sum, sender.ConfCommit) {
			return errors.New("confidential transfer does not conserve the sender's commitment")
		}
		sender.ConfCommit = append(HexBytes(nil), op.Change...)
		recip := state.Get(tx.To)
		next, err := addConf(recip.ConfCommit, op.Commit)
		if err != nil {
			return err
		}
		recip.ConfCommit = next
		set(tx.To, recip)
	case ConfUnshield:
		if len(sender.ConfCommit) != 32 {
			return errors.New("unshield: sender has no confidential balance")
		}
		if pool.Balance < tx.Amount {
			return errors.New("unshield exceeds the confidential pool")
		}
		pool.Balance -= tx.Amount
		set(confPoolKey, pool)
		sender.ConfCommit = append(HexBytes(nil), op.Change...)
		if sender.Balance+tx.Amount < sender.Balance {
			return errors.New("unshield balance overflow")
		}
		sender.Balance += tx.Amount
		noteCredit(&sender, prev-debit, height)
	}
	set(tx.From, sender)
	return chargeSponsor(state, tx, payerReserve, set)
}

func addConf(cur, delta []byte) (HexBytes, error) {
	if len(cur) == 0 {
		return append(HexBytes(nil), delta...), nil
	}
	sum, err := wallet.AddCommit(cur, delta)
	if err != nil {
		return nil, err
	}
	return HexBytes(sum), nil
}

func sumEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
