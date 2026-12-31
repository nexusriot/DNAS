package core

import (
	"path/filepath"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func TestDiskReadErrorFailsClosed(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "accounts")
	bc, err := OpenDisk(filepath.Join(dir, "chain.db"), statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()

	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))

	// Close the account file under the ledger so the next read cannot succeed.
	// A funded account must not then look empty.
	bc.mu.Lock()
	ds := bc.state.(*diskState)
	if err := ds.Flush(); err != nil {
		bc.mu.Unlock()
		t.Fatal(err)
	}
	ds.base.f.Close()
	ds.dirty = map[string]diskRec{}
	bc.mu.Unlock()

	_ = bc.Account(miner.Address())
	if bc.StateReadError() == nil {
		t.Fatal("closed account file produced no read error")
	}
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), nil)); err == nil {
		t.Fatal("block accepted after the account file could not be read")
	}
}
