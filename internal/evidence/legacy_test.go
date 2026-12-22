package evidence

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The journals in testdata were written by the sealer of release v0.1.0:
// two processes each, so two restarts, and seq as a JSON number. They are
// what an operator has on disk after an upgrade.

func TestJournalsOfRelease010StillVerify(t *testing.T) {
	pub, err := ParsePublicKey("testdata/journal-0.1.0.pub")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file     string
		opts     VerifyOptions
		verified int
	}{
		{file: "testdata/journal-0.1.0.jsonl"},
		{file: "testdata/journal-0.1.0-signed.jsonl"},
		{file: "testdata/journal-0.1.0-signed.jsonl", opts: VerifyOptions{PublicKey: pub}, verified: 4},
	} {
		rep, err := VerifyWith(tc.file, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		if !rep.OK || rep.Verdict != "valid" || rep.States.Valid != 4 || rep.Restarts != 2 ||
			rep.Count(CodeLegacyIntegerSeq) != 4 || rep.SignaturesVerified != tc.verified {
			t.Errorf("%s: %+v", tc.file, rep)
		}
	}
}

func TestSealerContinuesAJournalOfRelease010(t *testing.T) {
	old, err := os.ReadFile("testdata/journal-0.1.0.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	sealN(t, path, 2)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	added := data[len(old):]
	if !bytes.HasPrefix(data, old) || !bytes.Contains(added, []byte(`"seq":"4"`)) || !bytes.Contains(added, []byte(`"seq":"5"`)) {
		t.Fatalf("the old records must stay as they are, the new ones continue with a decimal string:\n%s", added)
	}

	var seqs []uint64
	if err := ScanJournal(path, 0, func(e JournalEntry) error { seqs = append(seqs, e.Seq); return nil }); err != nil {
		t.Fatal(err)
	}
	for i, seq := range seqs {
		if seq != uint64(i) {
			t.Fatalf("scan of the mixed journal reads seq %v", seqs)
		}
	}

	rep, err := Verify(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || len(seqs) != 6 || rep.States.Valid != 6 || rep.Restarts != 3 || rep.Count(CodeLegacyIntegerSeq) != 4 {
		t.Fatalf("%+v", rep)
	}
}
