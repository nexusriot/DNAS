package core

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flushedState writes a two-account ledger ("a", "b") and returns its path.
func flushedState(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "accounts")
	s, err := NewDiskState(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Put("a", Account{Balance: 1})
	s.Put("b", Account{Balance: 2})
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s.base.f.Close()
	return path
}

func patchFile(t *testing.T, path string, off int64, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(b, off); err != nil {
		t.Fatal(err)
	}
}

// Regression (ANALYSIS Tier 1 #19): the value length of a record was trusted
// as-is, so one corrupt prefix forced a make([]byte, 4 GiB).
func TestDiskStateRecordLengthIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    uint32
		want string
	}{
		{"huge", 0xFFFFFFFF, "cap"},
		{"past-region", 1 << 20, "data region"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := flushedState(t)
			var vl [4]byte
			binary.BigEndian.PutUint32(vl[:], tc.n)
			// Record 0 ("a") starts at the header: [2 key len]["a"][4 value len]...
			patchFile(t, path, diskStateHeader+2+1, vl[:])
			s, err := openDiskState(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.base.f.Close()
			_, _, err = s.base.recordAt(0)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("recordAt with a %d-byte length: %v, want an error mentioning %q", tc.n, err, tc.want)
			}
			// And the StateDB surface stops loudly rather than reading garbage.
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("Lookup on a corrupt record did not fail")
					}
				}()
				s.Lookup("a")
			}()
		})
	}
}

func TestDiskStateRejectsInconsistentLayout(t *testing.T) {
	path := flushedState(t)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], 1<<40) // index offset far past the file
	patchFile(t, path, 28, b[:])
	if _, err := openDiskState(path); err == nil || !strings.Contains(err.Error(), "layout") {
		t.Fatalf("open with an index past EOF: %v", err)
	}
}

// Regression (ANALYSIS Tier 1 #18): a failing flush was discarded with `_ =`,
// so the overlay grew without bound and nothing could see it.
func TestStateFlushFailuresAreReported(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "accounts")
	bc, err := OpenDisk(filepath.Join(dir, "chain.db"), statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()
	if st := bc.StateFlushStatus(); !st.Disk || !st.Healthy() || st.Failures != 0 {
		t.Fatalf("fresh status %+v", st)
	}
	// Make the next flush fail: its temp file's path is occupied by a directory.
	if err := os.Mkdir(statePath+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	bc.mu.Lock()
	ds := bc.state.(*diskState)
	for i := 0; i < diskFlushEvery; i++ {
		ds.Put(fmt.Sprintf("x%05d", i), Account{Balance: 1})
	}
	bc.maybeFlushState()
	bc.mu.Unlock()

	st := bc.StateFlushStatus()
	if st.Failures != 1 || st.ConsecutiveFailures != 1 || st.Healthy() || st.LastError == "" {
		t.Fatalf("after a failed flush: %+v", st)
	}
	if st.Dirty < diskFlushEvery {
		t.Fatalf("dirty = %d, the overlay should still hold the unflushed accounts", st.Dirty)
	}

	// Fix the cause: the next flush succeeds and the streak resets.
	if err := os.Remove(statePath + ".tmp"); err != nil {
		t.Fatal(err)
	}
	bc.mu.Lock()
	bc.maybeFlushState()
	bc.mu.Unlock()
	st = bc.StateFlushStatus()
	if !st.Healthy() || st.Flushes == 0 || st.Failures != 1 || st.Dirty != 0 {
		t.Fatalf("after recovery: %+v", st)
	}

	if mem := NewBlockchain().StateFlushStatus(); mem.Disk {
		t.Fatal("the in-memory ledger reported a disk status")
	}
}
