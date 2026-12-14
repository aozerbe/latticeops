package server

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"regexp"

	pgdb "github.com/aozerbe/latticeops/db"
	"github.com/aozerbe/latticeops/locale"
)

// settingTranscriptEpoch stores the per-database transcript epoch. Session ids
// (conv-<id>, exp<N>-worker-i<M>, ...) are sequential and therefore collide
// across database resets, while transcript files persist on disk under
// <dataDir>/transcripts/. Without namespacing, a fresh database's agents resume
// transcripts written by a previous database's unrelated sessions. The epoch is
// generated once per database and the transcript store is rooted at
// <dataDir>/transcripts/<epoch>/, so a new database never sees a predecessor's
// transcripts.
const settingTranscriptEpoch = "transcript_epoch"

// reEpochDir matches the directory names loadOrCreateTranscriptEpoch generates,
// so startup pruning never mistakes a foreign file layout for an epoch.
var reEpochDir = regexp.MustCompile(`\A[0-9a-f]{32}\z`)

// loadOrCreateTranscriptEpoch reads the database's transcript epoch, creating
// one on first use. InsertSettingIfAbsent + re-read makes concurrent first
// boots agree on a single winner.
func loadOrCreateTranscriptEpoch(pg *pgdb.DB) (string, error) {
	if v, ok, err := pg.GetSetting(settingTranscriptEpoch); err != nil {
		return "", err
	} else if ok && v != "" {
		return v, nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	if _, err := pg.InsertSettingIfAbsent(settingTranscriptEpoch, hex.EncodeToString(raw[:])); err != nil {
		return "", err
	}
	v, ok, err := pg.GetSetting(settingTranscriptEpoch)
	if err != nil {
		return "", err
	}
	if !ok || v == "" {
		return "", locale.NewError("transcript epoch setting missing after insert")
	}
	return v, nil
}

// transcriptsDir is the epoch-namespaced transcript store root. An empty epoch
// (managers built without a database, e.g. bare test fixtures) degenerates to
// the legacy flat layout.
func (m *Manager) transcriptsDir() string {
	if m.transcriptEpoch == "" {
		return filepath.Join(m.dir, "transcripts")
	}
	return filepath.Join(m.dir, "transcripts", m.transcriptEpoch)
}

// pruneForeignTranscriptEpochs best-effort removes epoch directories that do not
// belong to this database. They are unreachable residue of a previous database
// that shared this data dir; task archives carry their own transcript copies, so
// nothing resumable is lost. Legacy flat files directly under transcripts/ are
// left untouched — interrupted pre-epoch archive staging journals may still
// reference them.
func (m *Manager) pruneForeignTranscriptEpochs() {
	if m.transcriptEpoch == "" {
		return
	}
	root := filepath.Join(m.dir, "transcripts")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == m.transcriptEpoch || !reEpochDir.MatchString(entry.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			log.Printf(locale.Text(locale.ServerDefault(), "[transcripts] prune foreign epoch %s: %v"), entry.Name(), err)
		}
	}
}
