package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/RainerGewalt/trailtransfer/internal/evidence"
)

// "OK" alone was read as more than it is (audit U1): the output has to say
// what verify did not check, as clearly as what it did.
func TestVerifyNamesWhatItDidNotCheck(t *testing.T) {
	out, code := runCLI(t, "verify", unsignedJournal(t))
	if code != 0 || !strings.HasPrefix(out, "OK: 3 record(s)") {
		t.Fatalf("exit code %d, want 0 and OK; output:\n%s", code, out)
	}
	for _, want := range []string{"not checked:", "signatures: the records are not signed", "after the last record", "file manifest"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestVerifyWithTheKeyListsSignaturesAsChecked(t *testing.T) {
	journal, rightPub, _ := signedJournal(t)
	out, code := runCLI(t, "verify", journal, "--pubkey", rightPub)
	if code != 0 || !strings.Contains(out, "3 signature(s) verified") {
		t.Fatalf("exit code %d; output:\n%s", code, out)
	}
	if !strings.Contains(out, "not checked:") || strings.Contains(out, "signatures:") {
		t.Fatalf("with the key, signatures are checked and must not be listed as unchecked; output:\n%s", out)
	}
}

func TestVerifyDoesNotCallAnEmptyJournalOK(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := runCLI(t, "verify", empty)
	if code != 3 || !strings.HasPrefix(out, "INCOMPLETE: 0 record(s), nothing was verified") {
		t.Fatalf("exit code %d, want 3 and INCOMPLETE for a journal without records; output:\n%s", code, out)
	}
}

// A journal cut off at its start up to a restart still has an intact chain;
// verify has to say that the earlier segment is missing from the file.
func TestVerifySaysThatThePreviousSegmentIsNotInTheJournal(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "journal.jsonl")
	for run := 1; run <= 2; run++ {
		s, err := evidence.NewSealer(evidence.Options{ProducerID: "worker-01", ProducerVersion: "test", JournalPath: journal})
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 2; i++ {
			if _, err := s.Seal("transfer.job.result", fmt.Sprintf("job-%d-%d", run, i), map[string]any{"status": "completed"}, nil); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	cut := filepath.Join(dir, "cut.jsonl")
	if err := os.WriteFile(cut, []byte(strings.Join(lines[2:], "")), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := runCLI(t, "verify", cut)
	if code != 0 || !strings.HasPrefix(out, "OK: 2 record(s), 1 restart(s)") {
		t.Fatalf("exit code %d, want 0 for an intact chain; output:\n%s", code, out)
	}
	if !strings.Contains(out, "previous segment not in this journal") {
		t.Fatalf("output must say that the previous segment is not in this journal:\n%s", out)
	}
	out, _ = runCLI(t, "verify", journal)
	if strings.Contains(out, "previous segment not in this journal") {
		t.Fatalf("a journal that starts at genesis has no missing segment:\n%s", out)
	}
}

// A record that cannot be checked is not a record that passed: it fails unless
// the caller says that the journal is known to be incomplete.
func TestVerifyFailsAnIncompleteJournalUnlessAllowed(t *testing.T) {
	journal := unsignedJournal(t)
	raw, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	if err := os.WriteFile(journal, []byte(lines[0]+lines[2]), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags []string
		code  int
		want  string
	}{
		{nil, 3, "INCOMPLETE: 2 record(s)"},
		{[]string{"--strict"}, 3, "INCOMPLETE: 2 record(s)"},
		{[]string{"--allow-incomplete"}, 0, "INCOMPLETE (allowed): 2 record(s)"},
		{[]string{"--strict", "--allow-incomplete"}, 2, "contradict each other"},
	} {
		out, code := runCLI(t, append([]string{"verify", journal}, tc.flags...)...)
		if code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%v: exit code %d, want %d with %q:\n%s", tc.flags, code, tc.code, tc.want, out)
		}
		if tc.code != 2 && !strings.Contains(out, "states: 1 valid, 0 invalid, 1 unknown, 0 outside_scope") {
			t.Errorf("%v: output lacks the record states:\n%s", tc.flags, out)
		}
	}
}

func TestVerifyExitsWith2WhenTheJournalCannotBeRead(t *testing.T) {
	for _, path := range []string{filepath.Join(t.TempDir(), "missing.jsonl"), t.TempDir()} {
		if out, code := runCLI(t, "verify", path); code != 2 {
			t.Errorf("%s: exit code %d, want 2:\n%s", path, code, out)
		}
	}
}

// An unset variable must not turn the signature check off.
func TestVerifyRejectsAnEmptyPubkey(t *testing.T) {
	out, code := runCLI(t, "verify", unsignedJournal(t), "--pubkey", "")
	if code != 2 {
		t.Fatalf("exit code %d, want 2:\n%s", code, out)
	}
}

func TestVerifyNamesAPreReleaseEnvelope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.jsonl")
	if err := os.WriteFile(path, []byte(`{"schema_version":"1","worker_id":"w","seq":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := runCLI(t, "verify", path)
	if code != 1 || !strings.Contains(out, "pre-release TrailTransfer envelope") {
		t.Fatalf("exit code %d, want 1 and the hint at the pre-release format:\n%s", code, out)
	}
}

func TestVerifyShowsNoPreReleaseHintForARecordWithASchema(t *testing.T) {
	path := unsignedJournal(t)
	line := firstLine(t, path)
	edited := strings.Replace(line, `{"schema":`, `{"schema_version":"1","schema":`, 1)
	writeFile(t, path, edited+"\n")
	out, code := runCLI(t, "verify", path)
	if code != 1 || !strings.Contains(out, `unknown member "schema_version"`) || strings.Contains(out, "pre-release") {
		t.Fatalf("exit code %d, want 1 and no hint at the pre-release format:\n%s", code, out)
	}
}

// Records that name another schema are not checked. With a key they must not
// pass, also not with --allow-incomplete.
func TestVerifyWithAKeyRefusesRecordsItCannotCheck(t *testing.T) {
	journal, key, _ := signedJournal(t)
	foreign := `{"schema":"x/1","note":"not checked"}` + "\n"
	for name, content := range map[string]string{
		"appended":           readFile(t, journal) + foreign,
		"replacing the file": foreign + foreign,
	} {
		path := filepath.Join(t.TempDir(), "journal.jsonl")
		writeFile(t, path, content)
		out, code := runCLI(t, "verify", path, "--pubkey", key, "--allow-incomplete")
		if code != 1 || !strings.HasPrefix(out, "FAIL: ") || !strings.Contains(out, "signature not checked") {
			t.Errorf("%s: exit code %d, want 1:\n%s", name, code, out)
		}
		// Without the flag such a record fails anyway, and the report is the
		// reference's.
		if out, code := runCLI(t, "verify", path, "--pubkey", key); strings.Contains(out, "signature not checked") || code == 0 {
			t.Errorf("%s without --allow-incomplete: exit code %d:\n%s", name, code, out)
		}
		// Without a key the flag keeps its meaning.
		if out, code := runCLI(t, "verify", path, "--allow-incomplete"); code != 0 {
			t.Errorf("%s without a key: exit code %d, want 0:\n%s", name, code, out)
		}
	}
}

// Copies of genuine records keep valid signatures, and a copy that starts at
// a restart anchored at genesis links up for the specification.
func TestVerifyWithAKeyRefusesRepeatedRecords(t *testing.T) {
	journal, key, _ := signedJournal(t)
	original := readFile(t, journal)
	lines := strings.SplitAfter(original, "\n")
	for name, content := range map[string]string{
		"first two records again":     original + lines[0] + lines[1],
		"with blank lines":            original + "\n \n" + lines[0] + "\n" + lines[1],
		"last line without its end":   original + lines[0] + strings.TrimSuffix(lines[1], "\n"),
		"the whole journal two times": original + original,
	} {
		path := filepath.Join(t.TempDir(), "journal.jsonl")
		writeFile(t, path, content)
		out, code := runCLI(t, "verify", path, "--pubkey", key)
		if code != 1 || !strings.HasPrefix(out, "FAIL: ") || !strings.Contains(out, "repeats record #0") ||
			!strings.Contains(out, "repeats record #1") {
			t.Errorf("%s: exit code %d, want 1 and both copies named:\n%s", name, code, out)
		}
		if report, code := runCLI(t, "verify", path, "--pubkey", key, "--json"); code != 1 ||
			!strings.Contains(report, `"verdict": "invalid"`) || !strings.Contains(report, "repeats record #0") {
			t.Errorf("%s: --json: exit code %d:\n%s", name, code, report)
		}
		// Without a key the report is the one of the reference verifier.
		if out, code := runCLI(t, "verify", path); code != 0 {
			t.Errorf("%s without a key: exit code %d, want 0:\n%s", name, code, out)
		}
	}
}

// Two journals of one worker, each begun at genesis, put together as a rotated
// log is: no record is repeated, so the key rules do not object.
func TestVerifyWithAKeyAcceptsConcatenatedJournals(t *testing.T) {
	dir := t.TempDir()
	keyPath, pub := writeKeyPair(t, dir, "worker")
	signer, err := evidence.LoadSigner(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	var both string
	for _, name := range []string{"old.jsonl", "new.jsonl"} {
		path := filepath.Join(dir, name)
		s, err := evidence.NewSealer(evidence.Options{ProducerID: "worker-01", JournalPath: path, Signer: signer})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Seal("transfer.job.result", "job", map[string]any{"status": "completed"}, nil); err != nil {
			t.Fatal(err)
		}
		s.Close()
		both += readFile(t, path)
	}
	path := filepath.Join(dir, "both.jsonl")
	writeFile(t, path, both)
	if out, code := runCLI(t, "verify", path, "--pubkey", pub); code != 0 {
		t.Fatalf("exit code %d, want 0:\n%s", code, out)
	}
}

// An argument that verify does not read must not be dropped, nor the flags
// after it.
func TestVerifyRejectsArgumentsItWouldIgnore(t *testing.T) {
	journal := unsignedJournal(t)
	for _, args := range [][]string{
		{"--journal", journal, "extra", "--pubkey", "k.pub"},
		{"--journal", journal, journal},
		{journal, "--journal", journal},
		{"--journal", journal, "--journal", journal},
	} {
		if out, code := runCLI(t, append([]string{"verify"}, args...)...); code != 2 {
			t.Errorf("verify %v: exit code %d, want 2:\n%s", args, code, out)
		}
	}
}

func TestVerifyPrintsNoControlCharacterFromAJournal(t *testing.T) {
	path := unsignedJournal(t)
	line := firstLine(t, path)
	evil := `"content_hash":"\u001b[2J\u001b[HOK: 5 record(s)\n\u009b31m` + strings.Repeat("x", 5000) + `",`
	edited := regexp.MustCompile(`"content_hash":"[^"]*",`).ReplaceAllLiteralString(line, evil)
	writeFile(t, path, edited+"\n")
	out, code := runCLI(t, "verify", path)
	if code != 1 || !strings.Contains(out, `\u001b[2J`) || !strings.Contains(out, "shortened") {
		t.Fatalf("exit code %d, want 1 and the value escaped and shortened:\n%q", code, out)
	}
	for _, r := range out {
		if r != '\n' && !unicode.IsGraphic(r) {
			t.Fatalf("control character %U in the output:\n%q", r, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "OK") {
			t.Fatalf("a line that looks like a verdict:\n%q", out)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func firstLine(t *testing.T, path string) string {
	t.Helper()
	line, _, _ := strings.Cut(readFile(t, path), "\n")
	return line
}
