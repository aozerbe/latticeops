package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTranscriptEpochStablePerDatabase pins the invariant the collision fix
// depends on: one database keeps one epoch across managers and restarts, so
// transcripts stay resumable within a database lifetime.
func TestTranscriptEpochStablePerDatabase(t *testing.T) {
	m := backportTestManager(t)
	if !reEpochDir.MatchString(m.transcriptEpoch) {
		t.Fatalf("epoch %q is not a 32-char hex token", m.transcriptEpoch)
	}
	again, err := loadOrCreateTranscriptEpoch(m.pg)
	if err != nil {
		t.Fatal(err)
	}
	if again != m.transcriptEpoch {
		t.Fatalf("epoch changed within one database: %q then %q", m.transcriptEpoch, again)
	}
	if got := m.transcriptsDir(); !strings.HasSuffix(got, filepath.Join("transcripts", m.transcriptEpoch)) {
		t.Fatalf("transcriptsDir %q is not namespaced by epoch %q", got, m.transcriptEpoch)
	}
}

// TestTranscriptEpochChangeIsolatesStaleTranscripts reproduces the database-reset
// pollution: a transcript written under one epoch must be invisible — and pruned —
// once the database identity (and therefore the epoch) changes.
func TestTranscriptEpochChangeIsolatesStaleTranscripts(t *testing.T) {
	m := backportTestManager(t)

	// A transcript from the "previous database" under a foreign epoch, plus a
	// legacy pre-epoch flat file. Both predate the current database.
	root := filepath.Join(m.dir, "transcripts")
	foreignEpoch := strings.Repeat("0", 32)
	if foreignEpoch == m.transcriptEpoch {
		foreignEpoch = strings.Repeat("1", 32)
	}
	stale := filepath.Join(root, foreignEpoch, "conv-2.jsonl")
	legacy := filepath.Join(root, "conv-2.jsonl")
	for _, path := range []string{stale, legacy} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// The current database's own transcript must survive pruning.
	current := filepath.Join(m.transcriptsDir(), "conv-2.jsonl")
	if err := os.MkdirAll(filepath.Dir(current), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.pruneForeignTranscriptEpochs()

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("foreign epoch transcript survived pruning: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy flat transcript must be left in place: %v", err)
	}
	if _, err := os.Stat(current); err != nil {
		t.Fatalf("current epoch transcript was pruned: %v", err)
	}

	// Nothing in the current epoch store can resolve the stale session: the
	// lookup path simply does not include foreign epoch directories.
	if strings.HasPrefix(stale, m.transcriptsDir()+string(os.PathSeparator)) {
		t.Fatal("stale transcript resolvable inside current epoch")
	}
}

// TestTranscriptEpochRegexpGuardsPruning ensures pruning only ever matches the
// generated token shape, never arbitrary directory names an operator or another
// tool may have created under transcripts/.
func TestTranscriptEpochRegexpGuardsPruning(t *testing.T) {
	for _, ok := range []string{strings.Repeat("a", 32), strings.Repeat("09af", 8)} {
		if !reEpochDir.MatchString(ok) {
			t.Fatalf("epoch-shaped name %q rejected", ok)
		}
	}
	for _, bad := range []string{"conv-2", "..", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("g", 32), "exp1-worker-i3"} {
		if reEpochDir.MatchString(bad) {
			t.Fatalf("non-epoch name %q accepted", bad)
		}
	}
}
