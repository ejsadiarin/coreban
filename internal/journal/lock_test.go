package journal_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ejsadiarin/coreban/internal/journal"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// twoProcesses is one made-up journal folder seen by two Folders on one
// database, as two coreban-api replicas on the same node see it.
func twoProcesses(t *testing.T) (a, b *journal.Folder) {
	t.Helper()
	pool := testharness.Postgres(t)
	d := t.TempDir()
	dir, assets := filepath.Join(d, "Journal"), filepath.Join(d, "assets")
	for _, p := range []string{dir, assets} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	at := func() time.Time { return time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC) }
	a = &journal.Folder{Dir: dir, Assets: assets, Now: at, Pool: pool}
	b = &journal.Folder{Dir: dir, Assets: assets, Now: at, Pool: pool}
	return a, b
}

// A write waits while another process holds the journal's lock.
func TestJournalWriteWaitsForAnotherProcess(t *testing.T) {
	a, _ := twoProcesses(t)
	pool := testharness.Postgres(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), "SELECT pg_advisory_xact_lock(hashtextextended('coreban.journal', 0))"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := a.Write(t.Context(), "20261212 Wait", "x\n", nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("write finished while another process held the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("write still waiting after the lock was let go")
	}
}

// Two processes editing one entry from the same base: neither edit is
// lost. Each is in the file, merged, or kept as a conflict copy.
func TestJournalEditsFromTwoProcessesLoseNothing(t *testing.T) {
	for round := range 20 {
		a, b := twoProcesses(t)
		base := "one\ntwo\nthree\n"
		if _, err := a.Write(t.Context(), "20261212 E", base, nil); err != nil {
			t.Fatal(err)
		}
		edits := []string{"ONE\ntwo\nthree\n", "one\ntwo\nTHREE\n"}
		marks := []string{"ONE", "THREE"} // the word each edit changed
		if round%2 == 1 {
			edits[1], marks[1] = "UNO\ntwo\nthree\n", "UNO" // the same line: one becomes a copy
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, f := range []*journal.Folder{a, b} {
			wg.Go(func() { _, errs[i] = f.Write(t.Context(), "20261212 E", edits[i], &base) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		var all strings.Builder
		files, _ := os.ReadDir(a.Dir)
		for _, fe := range files {
			if fe.IsDir() {
				continue
			}
			bs, _ := os.ReadFile(filepath.Join(a.Dir, fe.Name()))
			all.Write(bs)
		}
		for i, m := range marks {
			if !strings.Contains(all.String(), m) {
				t.Fatalf("round %d: edit %q lost; folder holds %q", round, edits[i], all.String())
			}
		}
	}
}

// Two processes making the same new entry with different text: one makes
// it, the other is told it exists.
func TestJournalCreatesFromTwoProcessesClash(t *testing.T) {
	a, b := twoProcesses(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, f := range []*journal.Folder{a, b} {
		wg.Go(func() { _, errs[i] = f.Write(t.Context(), "20261212 New", []string{"a\n", "b\n"}[i], nil) })
	}
	wg.Wait()
	made, clashed := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			made++
		case errors.Is(err, journal.ErrExists):
			clashed++
		default:
			t.Fatal(err)
		}
	}
	if made != 1 || clashed != 1 {
		t.Fatalf("made %d, clashed %d; want 1 and 1", made, clashed)
	}
}
