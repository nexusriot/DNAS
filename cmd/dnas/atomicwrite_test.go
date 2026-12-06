package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Escrow, invoice and anchor records are written through a temporary file and a
// rename, owner-only: a crash mid-write leaves the previous file intact, and an
// escrow's role assignments are nobody else's business.
func TestRecordFilesAreWrittenAtomicallyAndPrivately(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]func(string) error{
		"escrow.json":  func(p string) error { return writeEscrow(p, escrowFile{Version: 1}) },
		"invoice.json": func(p string) error { return writeInvoice(p, invoiceFile{Version: 1}) },
		"anchor.json":  func(p string) error { return writeReceipt(p, anchorReceipt{}) },
	}
	for name, write := range cases {
		path := filepath.Join(dir, name)
		// A looser pre-existing file is replaced, not inherited: os.WriteFile
		// would have kept its 0644.
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := write(path); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", name, info.Mode().Perm())
		}
	}
	// No temporary files are left behind.
	entries, _ := os.ReadDir(dir)
	if len(entries) != len(cases) {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("directory holds %v, want only the %d records", names, len(cases))
	}
}
