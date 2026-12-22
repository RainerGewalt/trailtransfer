package evidence

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	reference "github.com/RainerGewalt/trail-evidence/go/evidence"
)

// mutate decodes record i of the journal, lets fn change it, re-encodes it
// without recomputing any hash, and writes the journal back.
func mutate(t *testing.T, path string, i int, fn func(r *Record)) {
	t.Helper()
	lines := readRecords(t, path)
	r := decode(t, lines[i])
	fn(&r)
	out, err := json.Marshal(&r)
	if err != nil {
		t.Fatal(err)
	}
	lines[i] = out
	writeRecords(t, path, lines)
}

// reseal recomputes content_hash and chain_hash of record i so that only
// chain-level checks can expose the change.
func reseal(t *testing.T, path string, i int, fn func(r *Record)) {
	t.Helper()
	mutate(t, path, i, func(r *Record) {
		fn(r)
		r.ContentHash, _ = ContentHashOf(r.Payload)
		r.ChainHash, _ = r.computeChainHash()
	})
}

// verifyReader is Verify for records held in memory.
func verifyReader(r io.Reader, pub ed25519.PublicKey) (VerifyReport, error) {
	rep := VerifyReport{reference.VerifyStream(r, reference.Options{PublicKey: pub, RequireSignatures: pub != nil})}
	return rep, rep.Err()
}

func codes(rep VerifyReport) string {
	var b strings.Builder
	for _, f := range rep.Findings {
		b.WriteString(f.Class)
		b.WriteString(" ")
	}
	return b.String()
}

func TestVerifyIntactChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 5)
	rep, err := Verify(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.Records != 5 || rep.Restarts != 1 || rep.Count(CodeRestart) != 1 || len(rep.Findings) != 1 {
		t.Fatalf("expected OK with exactly the genesis restart, got %+v", rep)
	}
}

func TestVerifyEmptyJournalIsIncomplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Also with allow-incomplete: an empty file shows nothing about any record.
	rep, err := VerifyWith(path, VerifyOptions{AllowIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || rep.Verdict != "incomplete" || rep.ExitCode() != 3 || rep.Records != 0 {
		t.Fatalf("empty journal: %+v", rep)
	}
}

func TestVerifyHashMismatchOnPayloadTamper(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 3)
	data, _ := os.ReadFile(path)
	data = bytes.Replace(data, []byte(`"n":1`), []byte(`"n":9`), 1)
	os.WriteFile(path, data, 0o600)

	rep, _ := Verify(path, nil)
	// content_hash no longer matches the payload, and chain_hash no longer
	// matches the core built from the recomputed content_hash.
	if rep.OK || rep.Verdict != "invalid" || rep.Count(CodeHashMismatch) != 2 || rep.Count(CodeChainBreak) != 0 {
		t.Fatalf("payload tamper must be two hash_mismatch findings on one record: %+v %s", rep, codes(rep))
	}
	if rep.Findings[1].Seq == nil || *rep.Findings[1].Seq != 1 || !strings.Contains(rep.Findings[1].Message, "content_hash") {
		t.Fatalf("finding must name the record and the content hash: %+v", rep.Findings)
	}
}

func TestVerifyHashMismatchOnCoreTamper(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	mutate(t, path, 1, func(r *Record) { r.Actor.ID = "mallory" })

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Count(CodeHashMismatch) != 1 {
		t.Fatalf("core tamper must be a hash_mismatch: %+v", rep)
	}
	if !strings.Contains(rep.Findings[1].Message, "chain_hash") {
		t.Fatalf("finding must name the chain hash: %+v", rep.Findings)
	}
}

func TestVerifyDeletedRecordMakesTheJournalIncomplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 4)
	lines := readRecords(t, path)
	writeRecords(t, path, [][]byte{lines[0], lines[1], lines[3]}) // drop seq 2

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Verdict != "incomplete" || rep.ExitCode() != 3 || rep.States.Unknown != 1 ||
		rep.Count(CodeSeqGap) != 1 || rep.Errors != 0 {
		t.Fatalf("a removed record makes its successor unknown: %+v %s", rep, codes(rep))
	}
	rep, _ = VerifyWith(path, VerifyOptions{AllowIncomplete: true})
	if !rep.OK || rep.Verdict != "incomplete" || rep.ExitCode() != 0 || rep.States.Unknown != 1 {
		t.Fatalf("allow-incomplete changes what passes, not the state: %+v", rep)
	}
}

func TestVerifyChainBreakOnReorder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 3)
	lines := readRecords(t, path)
	writeRecords(t, path, [][]byte{lines[0], lines[2], lines[1]})

	rep, _ := Verify(path, nil)
	// seq 2 comes early (its predecessor is not there yet), then seq 1 goes
	// back behind it.
	if rep.OK || rep.Verdict != "invalid" || rep.Count(CodeSeqGap) != 1 ||
		rep.Count(CodeChainBreak) != 1 || rep.Count(CodeSeqMismatch) != 1 {
		t.Fatalf("reordering two records must be invalid: %+v %s", rep, codes(rep))
	}
}

func TestVerifySeqMismatchWithoutHashBreak(t *testing.T) {
	// A gap whose links were re-sealed by someone holding the journal: seq
	// jumps but prev_hash is consistent. That says nothing is missing and a
	// record is, so it is wrong, not merely incomplete.
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 3)
	reseal(t, path, 2, func(r *Record) { r.Seq = 7 })

	rep, _ := VerifyWith(path, VerifyOptions{AllowIncomplete: true})
	if rep.OK || rep.Verdict != "invalid" || rep.Count(CodeSeqMismatch) != 1 ||
		rep.Count(CodeSeqGap) != 0 || rep.Count(CodeChainBreak) != 0 || rep.Count(CodeHashMismatch) != 0 {
		t.Fatalf("expected exactly one seq_mismatch: %+v %s", rep, codes(rep))
	}
}

func TestVerifyDoesNotCascadeAfterABreak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 6)
	lines := readRecords(t, path)
	writeRecords(t, path, append(lines[:2], lines[3:]...)) // drop one in the middle

	rep, _ := Verify(path, nil)
	if rep.Count(CodeSeqGap) != 1 || rep.Count(CodeAfterUnknown) != 1 || rep.Errors != 0 ||
		rep.States.Unknown != 1 || rep.States.Valid != 4 {
		t.Fatalf("records after the gap are intact and must not be reported: %+v %s", rep, codes(rep))
	}
}

func TestVerifyRestartIsNotABreak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	sealN(t, path, 2) // second process: restart anchored at record 1
	sealN(t, path, 1) // third process

	rep, _ := Verify(path, nil)
	if !rep.OK || rep.Restarts != 3 || rep.Count(CodeRestart) != 3 || rep.Count(CodeChainBreak) != 0 || rep.Count(CodeSeqGap) != 0 {
		t.Fatalf("restarts must be reported separately and keep OK: %+v %s", rep, codes(rep))
	}
}

func TestVerifyRestartWithWrongAnchorIsABreak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	sealN(t, path, 1)
	// The restart record anchors at a hash that is neither the last record
	// before it nor genesis.
	other := "sha256:" + strings.Repeat("ab", 32)
	reseal(t, path, 2, func(r *Record) { r.AnchorHash = other; r.PrevHash = other })

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Count(CodeChainBreak) != 1 || rep.Count(CodeRestart) != 2 {
		t.Fatalf("a restart that does not continue the file is a chain_break: %+v %s", rep, codes(rep))
	}
}

// The specification accepts a restart anchored at genesis: the producer says
// that it knew no predecessor. In an unsigned journal this gives a forger
// nothing: whoever can re-seal the restart record can also anchor it at the
// record that is left before it.
func TestVerifyRestartAnchoredAtGenesisIsANotice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	sealN(t, path, 1)
	reseal(t, path, 2, func(r *Record) { r.AnchorHash = GenesisHash; r.PrevHash = GenesisHash })

	rep, _ := Verify(path, nil)
	if !rep.OK || rep.Count(CodeRestart) != 2 || !strings.Contains(codes(rep), CodeRestart) {
		t.Fatalf("%+v %s", rep, codes(rep))
	}
	if !strings.Contains(rep.Findings[1].Message, "anchor unknown: genesis") {
		t.Fatalf("the notice must say that the anchor is unknown: %+v", rep.Findings)
	}
}

func TestVerifyRestartPrevHashMustEqualAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 1)
	sealN(t, path, 1)
	reseal(t, path, 1, func(r *Record) { r.PrevHash = GenesisHash }) // anchor stays correct

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Count(CodeSchemaInvalid) != 1 || !strings.Contains(codes(rep), CodeSchemaInvalid) {
		t.Fatalf("prev_hash != anchor_hash on a restart is schema_invalid: %+v %s", rep, codes(rep))
	}
}

func TestVerifyRestartAllowsAnySeq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	sealN(t, path, 1)
	reseal(t, path, 2, func(r *Record) { r.Seq = 0 })

	rep, _ := Verify(path, nil)
	if !rep.OK || rep.Count(CodeSeqGap) != 0 {
		t.Fatalf("seq may take any value on a restart: %+v %s", rep, codes(rep))
	}
}

func TestVerifySchemaInvalid(t *testing.T) {
	cases := map[string]func(r *Record){
		"bad producer kind": func(r *Record) { r.Producer.Kind = "worker" },
		"bad event type":    func(r *Record) { r.EventType = "result" },
		"bad time source":   func(r *Record) { r.Time.Source = "wallclock" },
		"bad actor auth":    func(r *Record) { r.Actor.Auth = "unknown" },
		"bad hash format":   func(r *Record) { r.PrevHash = "deadbeef" },
		"bad time":          func(r *Record) { r.Time.RecordedAt = "2026-11-02 10:00:00" },
		"anchor w/o flag":   func(r *Record) { r.AnchorHash = GenesisHash },
		"empty policy":      func(r *Record) { r.Policy = Policy{Hash: GenesisHash} },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 2)
			reseal(t, path, 1, fn)
			rep, _ := Verify(path, nil)
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 {
				t.Fatalf("%s must be schema_invalid: %+v %s", name, rep, codes(rep))
			}
		})
	}
}

func TestVerifyMissingMemberIsSchemaInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 1)
	data, _ := os.ReadFile(path)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(bytes.TrimSpace(data), &m)
	delete(m, "policy")
	out, _ := json.Marshal(m)
	os.WriteFile(path, append(out, '\n'), 0o600)

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Count(CodeSchemaInvalid) != 1 || !strings.Contains(rep.Findings[0].Message, "policy") {
		t.Fatalf("%+v", rep)
	}
}

func TestVerifyInvalidJSONLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	lines := readRecords(t, path)
	writeRecords(t, path, [][]byte{lines[0], []byte(`{"schema": `), lines[1]})

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Count(CodeSchemaInvalid) != 1 || rep.Records != 3 {
		t.Fatalf("%+v %s", rep, codes(rep))
	}
	if rep.Findings[1].Seq != nil {
		t.Fatalf("unreadable record has no seq: %+v", rep.Findings[1])
	}
}

func TestVerifyLegacyEnvelopeIsSchemaInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	legacy := `{"schema_version":"1","worker_id":"w","seq":1,"prev_hash":"` + GenesisHash + `","event_type":"result","recorded_at":"2026-01-01T00:00:00Z","time_source":"system","payload":{},"content_hash":"` + GenesisHash + `","chain_hash":"` + GenesisHash + `"}`
	os.WriteFile(path, []byte(legacy+"\n"), 0o600)

	rep, _ := Verify(path, nil)
	if rep.OK || rep.Count(CodeSchemaInvalid) != 1 || !strings.Contains(rep.Findings[0].Message, `unknown member "schema_version"`) {
		t.Fatalf("%+v", rep)
	}
}

func TestVerifyStreamIDChangeWithoutRestartIsNotAccepted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	reseal(t, path, 1, func(r *Record) { r.StreamID = "worker-02" })

	// A journal may hold several streams. The moved record is then the start
	// of a stream whose predecessor is not there.
	rep, _ := Verify(path, nil)
	if rep.OK || rep.Verdict != "incomplete" || rep.States.Unknown != 1 || len(rep.Streams) != 2 {
		t.Fatalf("%+v %s", rep, codes(rep))
	}
}

func TestVerifyAcceptsKnownContextMember(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 1)
	lines := readRecords(t, path)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(lines[0], &m)
	m["context"] = json.RawMessage(`{"host":"edge-7","custom":{"values":[null,{"x":true}]}}`)
	out, _ := json.Marshal(m)
	writeRecords(t, path, [][]byte{out})

	rep, _ := Verify(path, nil)
	if !rep.OK {
		t.Fatalf("known informational context must not break verification: %+v", rep)
	}
}

func TestVerifyAcceptsFreePayloadAndContextValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	s, err := NewSealer(Options{
		JournalPath:     path,
		ProducerID:      "worker-01",
		ProducerVersion: "test",
		Policy:          NoPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seal("transfer.job.result", "job-1", map[string]any{
		"future_member": map[string]any{"items": []any{nil, "value"}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	line := addTopLevelMember(t, readRecords(t, path)[0], []byte(`"context"`), []byte(`{"future_context":{"nested":null}}`))
	writeRecords(t, path, [][]byte{line})
	rep, err := Verify(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("free payload and context contents must remain accepted: %+v", rep)
	}
}

func TestVerifyRejectsNonObjectContext(t *testing.T) {
	for _, context := range []string{`null`, `"free text"`, `[]`, `true`} {
		t.Run(context, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := addTopLevelMember(t, readRecords(t, path)[0], []byte(`"context"`), []byte(context))
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 || rep.Count(CodeHashMismatch) != 0 {
				t.Fatalf("non-object context %s must be rejected: %+v", context, rep)
			}
		})
	}
}

func TestRecordMarshalWritesDecimalStringSequence(t *testing.T) {
	encoded, err := json.Marshal(Record{Seq: 7})
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatal(err)
	}
	if string(members["seq"]) != `"7"` {
		t.Fatalf("seq must be written as a decimal string: %s", members["seq"])
	}
	if _, ok := members["profile"]; ok {
		t.Fatalf("empty optional profile unexpectedly changed sealed output: %s", encoded)
	}
}

func TestVerifyRejectsUnknownTopLevelMembers(t *testing.T) {
	for _, key := range []string{"future_member", "Payload"} {
		t.Run(key, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := readRecords(t, path)[0]
			line = addTopLevelMember(t, line, []byte(strconv.Quote(key)), []byte(`true`))
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 || rep.Count(CodeHashMismatch) != 0 {
				t.Fatalf("unknown member %q must be rejected as schema_invalid: %+v", key, rep)
			}
		})
	}
}

func TestVerifyRejectsUnknownTypedObjectMembers(t *testing.T) {
	cases := []struct {
		name   string
		object string
		member string
		value  []byte
	}{
		{name: "producer", object: "producer", member: "extra", value: []byte(`true`)},
		{name: "producer case alias", object: "producer", member: "ID", value: []byte(`"worker-01"`)},
		{name: "time", object: "time", member: "extra", value: []byte(`true`)},
		{name: "actor", object: "actor", member: "extra", value: []byte(`true`)},
		{name: "policy", object: "policy", member: "extra", value: []byte(`true`)},
		{name: "signature", object: "signature", member: "extra", value: []byte(`true`)},
		{name: "redaction", object: "redaction", member: "extra", value: []byte(`true`)},
		{name: "anchor", object: "anchor", member: "extra", value: []byte(`true`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := addNestedMember(t, readRecords(t, path)[0], tc.object, tc.member, tc.value)
			if tc.member == "ID" {
				var rec Record
				if err := json.Unmarshal(line, &rec); err != nil {
					t.Fatal(err)
				}
				if rec.Producer.ID != "worker-01" {
					t.Fatal("test alias must be accepted by Go's case-insensitive field matching")
				}
			}
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 || rep.Count(CodeHashMismatch) != 0 {
				t.Fatalf("unknown %s member %q must be rejected: %+v", tc.object, tc.member, rep)
			}
			found := false
			for _, finding := range rep.Findings {
				if strings.Contains(finding.Message, "unknown member") && strings.Contains(finding.Message, tc.object) {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected an unknown-member finding for %s: %+v", tc.object, rep.Findings)
			}
		})
	}
}

func TestVerifyRejectsNullEnvelopeAndTypedMembers(t *testing.T) {
	cases := []struct {
		name   string
		object string
		member string
	}{
		{name: "context", member: "context"},
		{name: "signature", member: "signature"},
		{name: "signature member", object: "signature", member: "sig"},
		{name: "producer member", object: "producer", member: "version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := readRecords(t, path)[0]
			if tc.object == "" {
				line = addTopLevelMember(t, line, []byte(strconv.Quote(tc.member)), []byte(`null`))
			} else {
				line = addNestedMember(t, line, tc.object, tc.member, []byte(`null`))
			}
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 {
				t.Fatalf("null %s member must be rejected: %+v", tc.name, rep)
			}
		})
	}
}

func TestVerifyAcceptsProfileAndIncludesItInChainHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 1)
	line := readRecords(t, path)[0]
	var raw rawRecord
	if err := json.Unmarshal(line, &raw); err != nil {
		t.Fatal(err)
	}
	raw["profile"] = json.RawMessage(`"transfer.job.result/1"`)
	chainHash, err := ChainHashOf(raw)
	if err != nil {
		t.Fatal(err)
	}
	raw["chain_hash"], err = json.Marshal(chainHash)
	if err != nil {
		t.Fatal(err)
	}
	line, err = json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	writeRecords(t, path, [][]byte{line})

	rep, err := Verify(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("valid profile record must verify: %+v", rep)
	}

	raw["profile"] = json.RawMessage(`"transfer.job.result/2"`)
	tampered, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	rep, err = verifyReader(bytes.NewReader(append(tampered, '\n')), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || rep.Count(CodeHashMismatch) != 1 || !strings.Contains(rep.Findings[0].Message, "chain_hash") {
		t.Fatalf("changing a profile without resealing must break chain_hash: %+v", rep)
	}
}

func TestVerifyAcceptsStringSequenceWithoutChangingItsHashedForm(t *testing.T) {
	for _, seq := range []string{"0", "18446744073709551615"} {
		t.Run(seq, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			var raw rawRecord
			if err := json.Unmarshal(readRecords(t, path)[0], &raw); err != nil {
				t.Fatal(err)
			}
			raw["seq"], _ = json.Marshal(seq)
			chainHash, err := ChainHashOf(raw)
			if err != nil {
				t.Fatal(err)
			}
			raw["chain_hash"], err = json.Marshal(chainHash)
			if err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}

			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !rep.OK {
				t.Fatalf("canonical string sequence must verify with its original hashed form: %+v", rep)
			}
		})
	}
}

func TestVerifyRejectsSequenceWraparound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	sealN(t, path, 2)
	lines := readRecords(t, path)
	var first, second rawRecord
	if err := json.Unmarshal(lines[0], &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(lines[1], &second); err != nil {
		t.Fatal(err)
	}
	first["seq"] = json.RawMessage(`"18446744073709551615"`)
	firstHash, err := ChainHashOf(first)
	if err != nil {
		t.Fatal(err)
	}
	first["chain_hash"], _ = json.Marshal(firstHash)
	second["seq"] = json.RawMessage(`"0"`)
	second["prev_hash"], _ = json.Marshal(firstHash)
	secondHash, err := ChainHashOf(second)
	if err != nil {
		t.Fatal(err)
	}
	second["chain_hash"], _ = json.Marshal(secondHash)
	firstLine, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	secondLine, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}

	rep, err := verifyReader(bytes.NewReader(append(append(firstLine, '\n'), append(secondLine, '\n')...)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || rep.Count(CodeSeqMismatch) != 1 || rep.Count(CodeChainBreak) != 0 || rep.Count(CodeHashMismatch) != 0 {
		t.Fatalf("sequence must not wrap from uint64 max to zero: %+v", rep)
	}
}

func TestVerifyRejectsNoncanonicalStringSequence(t *testing.T) {
	for _, seq := range []string{"", "00", "07", "-1", "18446744073709551616"} {
		t.Run(seq, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			var raw rawRecord
			if err := json.Unmarshal(readRecords(t, path)[0], &raw); err != nil {
				t.Fatal(err)
			}
			raw["seq"], _ = json.Marshal(seq)
			line, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 {
				t.Fatalf("noncanonical sequence %q must be rejected: %+v", seq, rep)
			}
		})
	}
}

func TestVerifyRejectsNonIntegerNumericSequence(t *testing.T) {
	for _, seq := range []string{"-0", "1.0", "1e0", "-1", "18446744073709551616"} {
		t.Run(seq, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			var raw rawRecord
			if err := json.Unmarshal(readRecords(t, path)[0], &raw); err != nil {
				t.Fatal(err)
			}
			raw["seq"] = json.RawMessage(seq)
			line, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 {
				t.Fatalf("non-integer numeric seq %s must be rejected: %+v", seq, rep)
			}
		})
	}
}

func TestVerifyRejectsInvalidProfile(t *testing.T) {
	for _, profile := range []string{"transfer-job/1", "transfer.job/0", "transfer.job/01"} {
		t.Run(profile, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := readRecords(t, path)[0]
			line = addTopLevelMember(t, line, []byte(`"profile"`), []byte(strconv.Quote(profile)))
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 {
				t.Fatalf("invalid profile %q must be rejected: %+v", profile, rep)
			}
		})
	}
}

func TestVerifyRejectsDuplicateJSONMembers(t *testing.T) {
	cases := map[string]func(*testing.T, []byte) []byte{
		"top-level before original": func(t *testing.T, line []byte) []byte {
			return duplicateTopLevelPayload(t, line, []byte(`"payload"`), true)
		},
		"top-level after original": func(t *testing.T, line []byte) []byte {
			return duplicateTopLevelPayload(t, line, []byte(`"payload"`), false)
		},
		"escaped top-level name": func(t *testing.T, line []byte) []byte {
			return duplicateTopLevelPayload(t, line, []byte(`"pay\u006coad"`), true)
		},
		"escaped nested name": func(t *testing.T, line []byte) []byte {
			return duplicateNestedPayloadMember(t, line)
		},
	}

	for name, duplicate := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := duplicate(t, readRecords(t, path)[0])
			rep, err := verifyReader(bytes.NewReader(append(line, '\n')), nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) != 1 || rep.Count(CodeHashMismatch) != 0 {
				t.Fatalf("duplicate member must be rejected before hashes are checked: %+v", rep)
			}
		})
	}
}

func TestVerifySignedRecordRejectsDuplicateBeforeCheckingSignature(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	s, pub := signedSealer(t, dir, path)
	raw, err := s.Seal("transfer.job.result", "job-1", map[string]any{"status": "completed"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	line := duplicateTopLevelPayload(t, raw, []byte(`"payload"`), true)
	rep, err := verifyReader(bytes.NewReader(append(line, '\n')), pub)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || rep.Count(CodeSchemaInvalid) != 1 || rep.SignaturesVerified != 0 {
		t.Fatalf("ambiguous signed record must be rejected before signature verification: %+v", rep)
	}
}

func TestVerifyAcceptsKnownOptionalMembers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	s, pub := signedSealer(t, dir, path)
	line, err := s.Seal("transfer.job.result", "job-1", map[string]any{"status": "completed"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	record := make(map[string]json.RawMessage)
	if err := json.Unmarshal(line, &record); err != nil {
		t.Fatal(err)
	}
	record["context"] = json.RawMessage(`{"host":"edge-7"}`)
	record["correlation_id"] = json.RawMessage(`"corr-1"`)
	record["decision_id"] = json.RawMessage(`"decision-1"`)
	record["redaction"] = json.RawMessage(`{"fields":[],"method":"none"}`)
	record["anchor"] = json.RawMessage(`{"kind":"other","ref":"external-1"}`)
	line, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}

	rep, err := verifyReader(bytes.NewReader(append(line, '\n')), pub)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.SignaturesVerified != 1 {
		t.Fatalf("known optional members must preserve a valid signature: %+v", rep)
	}
}

func TestVerifyRejectsSchemaIncompleteTypedObjects(t *testing.T) {
	cases := []struct {
		name   string
		object string
		edit   func(map[string]json.RawMessage)
	}{
		{
			name:   "empty redaction",
			object: "redaction",
			edit:   func(map[string]json.RawMessage) {},
		},
		{
			name:   "missing producer.version",
			object: "producer",
			edit:   func(m map[string]json.RawMessage) { delete(m, "version") },
		},
		{
			name:   "missing anchor.kind",
			object: "anchor",
			edit: func(m map[string]json.RawMessage) {
				delete(m, "kind")
				m["ref"] = json.RawMessage(`"external-1"`)
			},
		},
		{
			name:   "invalid anchor.kind",
			object: "anchor",
			edit: func(m map[string]json.RawMessage) {
				m["kind"] = json.RawMessage(`"invalid"`)
				m["ref"] = json.RawMessage(`"external-1"`)
			},
		},
		{
			name:   "missing anchor.ref",
			object: "anchor",
			edit: func(m map[string]json.RawMessage) {
				m["kind"] = json.RawMessage(`"other"`)
				delete(m, "ref")
			},
		},
		{
			name:   "redaction fields type decode failure",
			object: "redaction",
			edit: func(m map[string]json.RawMessage) {
				m["fields"] = json.RawMessage(`"not-an-array"`)
				m["method"] = json.RawMessage(`"none"`)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 1)
			line := modifyNestedObject(t, readRecords(t, path)[0], tc.object, tc.edit)
			writeRecords(t, path, [][]byte{line})

			rep, err := Verify(path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Count(CodeSchemaInvalid) == 0 {
				t.Fatalf("%s must be rejected as schema_invalid: %+v", tc.name, rep)
			}
		})
	}
}

func TestVerifyRejectsInvalidRestartMetadataWithoutBreakingValidPrefix(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(rawRecord)
	}{
		{
			name: "chain_restart false",
			mutate: func(raw rawRecord) {
				raw["chain_restart"] = json.RawMessage(`false`)
			},
		},
		{
			name: "anchor_hash alone",
			mutate: func(raw rawRecord) {
				delete(raw, "chain_restart")
				raw["anchor_hash"], _ = json.Marshal(GenesisHash)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			sealN(t, path, 2)
			lines := readRecords(t, path)
			var raw rawRecord
			if err := json.Unmarshal(lines[1], &raw); err != nil {
				t.Fatal(err)
			}
			tc.mutate(raw)
			chainHash, err := ChainHashOf(raw)
			if err != nil {
				t.Fatal(err)
			}
			raw["chain_hash"], err = json.Marshal(chainHash)
			if err != nil {
				t.Fatal(err)
			}
			lines[1], err = json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			writeRecords(t, path, lines)

			rep, err := Verify(path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.OK || rep.Records != 2 || rep.Count(CodeSchemaInvalid) == 0 ||
				rep.Count(CodeChainBreak) != 0 {
				t.Fatalf("%s must be rejected without an unrelated chain break: %+v", tc.name, rep)
			}
		})
	}
}

func modifyNestedObject(t *testing.T, line []byte, object string, edit func(map[string]json.RawMessage)) []byte {
	t.Helper()
	var record map[string]json.RawMessage
	if err := json.Unmarshal(line, &record); err != nil {
		t.Fatal(err)
	}
	members := make(map[string]json.RawMessage)
	if raw, present := record[object]; present {
		if err := json.Unmarshal(raw, &members); err != nil {
			t.Fatal(err)
		}
	}
	edit(members)
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	record[object] = encoded
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func addTopLevelMember(t *testing.T, line, key, value []byte) []byte {
	t.Helper()
	end := bytes.LastIndexByte(line, '}')
	if end < 0 {
		t.Fatal("record has no closing object delimiter")
	}
	out := make([]byte, 0, len(line)+len(key)+len(value)+2)
	out = append(out, line[:end]...)
	out = append(out, ',')
	out = append(out, key...)
	out = append(out, ':')
	out = append(out, value...)
	out = append(out, line[end:]...)
	return out
}

func addNestedMember(t *testing.T, line []byte, object, member string, value []byte) []byte {
	t.Helper()
	var record map[string]json.RawMessage
	if err := json.Unmarshal(line, &record); err != nil {
		t.Fatal(err)
	}
	nested := make(map[string]json.RawMessage)
	if raw, ok := record[object]; ok {
		if err := json.Unmarshal(raw, &nested); err != nil {
			t.Fatal(err)
		}
	} else {
		switch object {
		case "signature":
			nested = map[string]json.RawMessage{
				"alg": json.RawMessage(`"ed25519"`), "key_id": json.RawMessage(`"key-1"`), "sig": json.RawMessage(`"synthetic"`),
			}
		case "redaction":
			nested = map[string]json.RawMessage{
				"fields": json.RawMessage(`[]`), "method": json.RawMessage(`"none"`),
			}
		case "anchor":
			nested = map[string]json.RawMessage{
				"kind": json.RawMessage(`"other"`), "ref": json.RawMessage(`"external-1"`),
			}
		default:
			t.Fatalf("test does not have a base %s object", object)
		}
	}
	if member == "ID" {
		delete(nested, "id")
	}
	nested[member] = json.RawMessage(value)
	raw, err := json.Marshal(nested)
	if err != nil {
		t.Fatal(err)
	}
	record[object] = raw
	out, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func duplicateTopLevelPayload(t *testing.T, line, duplicateKey []byte, before bool) []byte {
	t.Helper()
	var raw rawRecord
	if err := json.Unmarshal(line, &raw); err != nil {
		t.Fatal(err)
	}
	original := append([]byte(`"payload":`), raw["payload"]...)
	duplicate := append(append(append([]byte(nil), duplicateKey...), ':'), []byte(`{"injected":true}`)...)

	var replacement []byte
	if before {
		replacement = append(append(append([]byte(nil), duplicate...), ','), original...)
	} else {
		replacement = append(append(append([]byte(nil), original...), ','), duplicate...)
	}
	out := bytes.Replace(line, original, replacement, 1)
	if bytes.Equal(out, line) {
		t.Fatal("failed to insert duplicate payload member")
	}
	return out
}

func duplicateNestedPayloadMember(t *testing.T, line []byte) []byte {
	t.Helper()
	var raw rawRecord
	if err := json.Unmarshal(line, &raw); err != nil {
		t.Fatal(err)
	}
	payload := raw["payload"]
	duplicated := bytes.Replace(payload, []byte(`"n":0`), []byte(`"n":0,"\u006e":1`), 1)
	if bytes.Equal(duplicated, payload) {
		t.Fatal("test payload has no expected member")
	}
	original := append([]byte(`"payload":`), payload...)
	replacement := append([]byte(`"payload":`), duplicated...)
	out := bytes.Replace(line, original, replacement, 1)
	if bytes.Equal(out, line) {
		t.Fatal("failed to insert duplicate nested member")
	}
	return out
}
