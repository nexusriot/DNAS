package core

import "fmt"

// Relative timelocks (UpgradeCSV).
//
// An absolute timeout is a height chosen when the contract is signed. That is
// the wrong clock for a payment channel: the delay has to start when the close
// confirms, not when the state was last refreshed. CreditHeight is the height
// at which an account's coin balance last left zero, recorded from the
// activation height on and committed in the state root. A relative refund, and
// OP_CHECKSEQUENCEVERIFY, open Delay blocks after that height.

// MaxCSVDelay bounds a relative delay. A delay past this is refused at
// admission rather than left to sit in the mempool until a height no operator
// will wait for.
const MaxCSVDelay = 65535

// noteCredit records the funding height of an account whose coin balance just
// left zero. Called only after the balance has been updated. A credit before
// UpgradeCSV is active leaves CreditHeight unset, so a chain that never
// schedules the upgrade commits the same leaves it always did.
func noteCredit(acc *Account, prevBalance, height uint64) {
	if acc.Balance == 0 {
		acc.CreditHeight = 0
		return
	}
	if prevBalance == 0 && acc.CreditHeight == 0 && IsUpgradeActive(UpgradeCSV, height) {
		acc.CreditHeight = height
	}
}

// noteDebit clears the credit height of an account whose coin balance just
// returned to zero, so a later funding starts a new relative delay.
func noteDebit(acc *Account) {
	if acc.Balance == 0 {
		acc.CreditHeight = 0
	}
}

// checkHTLCRefund applies the refund clock. An absolute timeout is a height; a
// relative delay is measured from the funding height of the contract account.
func checkHTLCRefund(tx Transaction, height, creditHeight uint64) error {
	if tx.HTLC == nil || len(tx.Preimage) != 0 {
		return nil
	}
	if tx.HTLC.Delay == 0 {
		if height < tx.HTLC.Timeout {
			return fmt.Errorf("htlc refund before timeout (timeout %d > height %d)", tx.HTLC.Timeout, height)
		}
		return nil
	}
	if !IsUpgradeActive(UpgradeCSV, height) {
		return fmt.Errorf("relative htlc delays are not active at height %d", height)
	}
	if creditHeight == 0 {
		return fmt.Errorf("htlc refund before the contract's funding height is known")
	}
	open := creditHeight + tx.HTLC.Delay
	if open < creditHeight {
		return fmt.Errorf("htlc delay overflows")
	}
	if height < open {
		return fmt.Errorf("htlc refund before relative delay (funded at %d, delay %d, height %d)",
			creditHeight, tx.HTLC.Delay, height)
	}
	return nil
}

// checkRelativeLocks applies the relative clocks that need the sender's
// funding height. Absolute clocks stay in checkTxAtHeight.
func checkRelativeLocks(state StateDB, tx Transaction, height uint64) error {
	credit := state.Get(tx.From).CreditHeight
	if err := checkHTLCRefund(tx, height, credit); err != nil {
		return err
	}
	if tx.IsScript() {
		seq, err := tx.ScriptSequence()
		if err != nil {
			return nil // verification rejects a bad script; this only times a good one
		}
		return checkScriptSequence(tx, height, credit, seq)
	}
	return nil
}

// checkScriptSequence applies OP_CHECKSEQUENCEVERIFY. seq is the delay the
// script required; zero means the script has no relative constraint.
func checkScriptSequence(tx Transaction, height, creditHeight, seq uint64) error {
	if seq == 0 {
		return nil
	}
	if !IsUpgradeActive(UpgradeCSV, height) {
		return fmt.Errorf("relative script delays are not active at height %d", height)
	}
	if creditHeight == 0 {
		return fmt.Errorf("script sequence before the account's funding height is known")
	}
	open := creditHeight + seq
	if open < creditHeight || height < open {
		return fmt.Errorf("script sequence unmet (funded at %d, delay %d, height %d)",
			creditHeight, seq, height)
	}
	return nil
}
