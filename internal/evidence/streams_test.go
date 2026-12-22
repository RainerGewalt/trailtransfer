package evidence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A journal can hold several streams: stream_id is the worker_id, and an
// operator can change it, and change it back, between two starts. A restart
// has to anchor on the own stream (SPEC.md 4.2), wherever in the journal its
// last record is.

func openStream(t *testing.T, path, workerID string) *Sealer {
	t.Helper()
	s, err := NewSealer(Options{ProducerID: workerID, ProducerVersion: "test", JournalPath: path})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sealOne(t *testing.T, s *Sealer) Record {
	t.Helper()
	line, err := s.Seal("transfer.job.result", "job", map[string]any{"status": "completed"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rec Record
	if err := json.Unmarshal(line, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// run is one process: it starts, seals one record and stops.
func run(t *testing.T, path, workerID string) Record {
	t.Helper()
	s := openStream(t, path, workerID)
	defer s.Close()
	return sealOne(t, s)
}

func requireValid(t *testing.T, path string, records, restarts int) {
	t.Helper()
	rep, err := Verify(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.Records != records || rep.States.Valid != records || rep.Restarts != restarts {
		t.Fatalf("want %d valid records and %d restarts: %+v", records, restarts, rep.Findings)
	}
}

// A verdict alone would not show which hash a restart took: a verifier also
// accepts the genesis anchor. The tests therefore name the expected hash.

func TestSealerAnchorsOnItsOwnStreamAfterAChangedWorkerID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	// alpha seals two records, so that its first and its last hash differ.
	a := openStream(t, path, "alpha")
	a0 := sealOne(t, a)
	a1 := sealOne(t, a)
	a.Close()
	b0 := run(t, path, "beta")
	a2 := run(t, path, "alpha")

	if b0.Seq != 0 || b0.PrevHash != GenesisHash || !b0.ChainRestart || b0.AnchorHash != GenesisHash {
		t.Errorf("a new stream starts at genesis: %+v", b0)
	}
	if !a2.ChainRestart || a2.AnchorHash != a1.ChainHash || a2.PrevHash != a1.ChainHash || a2.Seq != 2 {
		t.Errorf("alpha must anchor on its own last hash %s (first: %s, last line: %s), got seq %d anchor %s prev %s",
			a1.ChainHash, a0.ChainHash, b0.ChainHash, a2.Seq, a2.AnchorHash, a2.PrevHash)
	}
	requireValid(t, path, 4, 3)
}

func TestSealerContinuesEachStreamOfAnInterleavedJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	a, b := openStream(t, path, "alpha"), openStream(t, path, "beta")
	var lastA, lastB Record
	for range 2 {
		lastA = sealOne(t, a)
		lastB = sealOne(t, b)
	}
	a.Close()
	b.Close()

	if rec := run(t, path, "alpha"); rec.Seq != 2 || rec.AnchorHash != lastA.ChainHash {
		t.Errorf("alpha continues at seq %d anchor %s, want 2 and %s", rec.Seq, rec.AnchorHash, lastA.ChainHash)
	}
	if rec := run(t, path, "beta"); rec.Seq != 2 || rec.AnchorHash != lastB.ChainHash {
		t.Errorf("beta continues at seq %d anchor %s, want 2 and %s", rec.Seq, rec.AnchorHash, lastB.ChainHash)
	}
	requireValid(t, path, 6, 4)
}

func TestSealerWithAChangedWorkerIDOnAnOlderJournal(t *testing.T) {
	old, err := os.ReadFile("testdata/journal-0.1.0.jsonl") // stream worker-01, seq 0 to 3
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(old)), "\n")
	var last Record
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := run(t, path, "worker-02"); rec.Seq != 0 || rec.AnchorHash != GenesisHash {
		t.Errorf("worker-02 is a new stream: %+v", rec)
	}
	if rec := run(t, path, "worker-01"); rec.Seq != 4 || rec.AnchorHash != last.ChainHash {
		t.Errorf("worker-01 continues at seq %d anchor %s, want 4 and %s", rec.Seq, rec.AnchorHash, last.ChainHash)
	}
	requireValid(t, path, 6, 4)
}
