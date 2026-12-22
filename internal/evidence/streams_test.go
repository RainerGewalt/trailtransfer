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

func TestSealerAnchorsOnItsOwnStreamAfterAChangedWorkerID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	a0 := run(t, path, "alpha")
	b0 := run(t, path, "beta")
	a1 := run(t, path, "alpha")

	if b0.Seq != 0 || b0.PrevHash != GenesisHash || !b0.ChainRestart || b0.AnchorHash != GenesisHash {
		t.Errorf("a new stream starts at genesis: %+v", b0)
	}
	if a1.Seq != 1 || a1.PrevHash != a0.ChainHash || !a1.ChainRestart || a1.AnchorHash != a0.ChainHash {
		t.Errorf("alpha continues alpha, not the last line of the journal: %+v", a1)
	}
	requireValid(t, path, 3, 3)
}

func TestSealerContinuesEachStreamOfAnInterleavedJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	a, b := openStream(t, path, "alpha"), openStream(t, path, "beta")
	for range 2 {
		sealOne(t, a)
		sealOne(t, b)
	}
	a.Close()
	b.Close()

	if rec := run(t, path, "alpha"); rec.Seq != 2 {
		t.Errorf("alpha continues at seq %d, want 2", rec.Seq)
	}
	if rec := run(t, path, "beta"); rec.Seq != 2 {
		t.Errorf("beta continues at seq %d, want 2", rec.Seq)
	}
	requireValid(t, path, 6, 4)
}

func TestSealerWithAChangedWorkerIDOnAnOlderJournal(t *testing.T) {
	old, err := os.ReadFile("testdata/journal-0.1.0.jsonl") // stream worker-01, seq 0 to 3
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := run(t, path, "worker-02"); rec.Seq != 0 || rec.AnchorHash != GenesisHash {
		t.Errorf("worker-02 is a new stream: %+v", rec)
	}
	if rec := run(t, path, "worker-01"); rec.Seq != 4 || !strings.Contains(string(old), `"chain_hash":"`+rec.AnchorHash+`"`) {
		t.Errorf("worker-01 continues its old records: %+v", rec)
	}
	requireValid(t, path, 6, 4)
}
