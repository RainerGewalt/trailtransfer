package evidence

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Finding codes reported by Verify. restart is informational; every other
// code marks the stream as not OK.
const (
	CodeHashMismatch     = "hash_mismatch"
	CodeChainBreak       = "chain_break"
	CodeSeqGap           = "seq_gap"
	CodeRestart          = "restart"
	CodeSignatureInvalid = "signature_invalid"
	CodeSchemaInvalid    = "schema_invalid"
)

// Finding is one observation about one record.
type Finding struct {
	Index   int    // 0-based line index of the record in the journal
	Seq     int64  // seq of the record, -1 when unreadable
	Code    string // one of the Code* constants
	Message string
}

func (f Finding) String() string {
	if f.Seq < 0 {
		return fmt.Sprintf("record #%d: %s: %s", f.Index, f.Code, f.Message)
	}
	return fmt.Sprintf("record #%d (seq %d): %s: %s", f.Index, f.Seq, f.Code, f.Message)
}

// VerifyReport is the outcome of checking an evidence journal.
type VerifyReport struct {
	Entries           int  // records seen
	OK                bool // no finding other than restarts
	Signed            bool // at least one record carried a signature
	SignaturesChecked int  // records whose signature was verified with pub
	Unsigned          int  // records without a signature, counted only when pub is given
	Restarts          int  // records with chain_restart=true
	// PreviousSegmentMissing is set when the first record is a restart
	// anchored at a chain_hash other than genesis: the segment it continues
	// is not in this file, so its records were not checked.
	PreviousSegmentMissing bool
	Findings               []Finding
}

// Count returns the number of findings with the given code.
func (r *VerifyReport) Count(code string) int {
	n := 0
	for _, f := range r.Findings {
		if f.Code == code {
			n++
		}
	}
	return n
}

var hashPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var eventTypePattern = regexp.MustCompile(`^[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+$`)
var profilePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+/[1-9][0-9]*$`)

const maxSequence = ^uint64(0)

var producerKinds = map[string]bool{"broker": true, "transfer-worker": true, "source-bridge": true, "ml-pipeline": true, "persistence": true, "other": true}
var timeSources = map[string]bool{"system": true, "ntp": true, "tsa": true, "seq-reconstructed": true, "unknown": true}
var actorAuths = map[string]bool{"broker-authenticated": true, "self-declared": true, "operator-token": true, "none": true}
var anchorKinds = map[string]bool{"trailmq": true, "tsa": true, "worm": true, "other": true}

// Verify independently re-checks an evidence journal following the Trail
// Evidence Record v1 algorithm: for each record in file order it checks the
// schema, recomputes content_hash and chain_hash, checks prev_hash against the
// previous chain_hash (or anchor_hash on a restart), checks seq continuity,
// and, when pub is given, verifies the signature. It needs nothing but the
// file.
//
// Without pub, unsigned records are fine and present signatures are not
// checked. With pub, every record must carry a signature that verifies with
// it: a missing signature is signature_invalid with the message "record is not
// signed", the same code and message the trail-evidence verifiers use with
// --require-signatures, and it is counted in Unsigned so that the report can
// tell missing from invalid signatures.
//
// Every record is checked; one damaged record does not hide later ones. After
// a record the walk continues from that record's own chain_hash and seq, so a
// single break produces a single finding.
//
// An unsigned chain detects modification, deletion and reordering. An actor
// who can rewrite the whole suffix of the journal can still forge a consistent
// chain; verifying with pub closes that gap, because the forger has no key to
// sign it and cannot leave the signatures out. Records cut off at the end of
// the journal need an anchor of the latest chain_hash outside the journal.
func Verify(journalPath string, pub ed25519.PublicKey) (VerifyReport, error) {
	f, err := os.Open(journalPath)
	if err != nil {
		return VerifyReport{}, err
	}
	defer f.Close()
	return VerifyReader(f, pub)
}

// VerifyReader verifies JSON Lines records read from r.
func VerifyReader(r io.Reader, pub ed25519.PublicKey) (VerifyReport, error) {
	rep := VerifyReport{OK: true}
	prev := GenesisHash
	var expectedSeq uint64
	sequenceExhausted := false
	streamID := ""

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		ln := bytes.TrimSpace(sc.Bytes())
		if len(ln) == 0 {
			continue
		}
		idx := rep.Entries
		rep.Entries++

		if err := rejectDuplicateJSONMembers(ln); err != nil {
			rep.add(idx, -1, CodeSchemaInvalid, err.Error())
			continue
		}

		var raw rawRecord
		if err := json.Unmarshal(ln, &raw); err != nil {
			rep.add(idx, -1, CodeSchemaInvalid, "invalid JSON: "+err.Error())
			continue
		}
		var rec Record
		if err := json.Unmarshal(ln, &rec); err != nil {
			rep.add(idx, -1, CodeSchemaInvalid, "record does not match trail.evidence/1 types: "+err.Error())
			continue
		}
		seq := int64(rec.Seq)

		if problems := schemaProblems(raw, &rec); len(problems) > 0 {
			for _, p := range problems {
				rep.add(idx, seq, CodeSchemaInvalid, p)
			}
			// Without a sound core the hashes cannot be judged. Re-sync on
			// whatever this record claims so the next one is judged on its own.
			if rec.ChainHash != "" {
				prev = rec.ChainHash
			}
			expectedSeq = rec.Seq + 1
			sequenceExhausted = rec.Seq == maxSequence
			continue
		}

		if got, err := ContentHashOf(rec.Payload); err != nil {
			rep.add(idx, seq, CodeSchemaInvalid, err.Error())
		} else if got != rec.ContentHash {
			rep.add(idx, seq, CodeHashMismatch, "content_hash does not match payload")
		}
		if want, err := ChainHashOf(raw); err != nil {
			rep.add(idx, seq, CodeSchemaInvalid, err.Error())
		} else if want != rec.ChainHash {
			rep.add(idx, seq, CodeHashMismatch, "chain_hash does not match record core")
		}

		if streamID == "" {
			streamID = rec.StreamID
		} else if rec.StreamID != streamID {
			rep.add(idx, seq, CodeChainBreak, fmt.Sprintf("stream_id changed from %q to %q", streamID, rec.StreamID))
		}

		if rec.ChainRestart {
			rep.Restarts++
			msg := fmt.Sprintf("chain restart anchored at %s", shortHash(rec.AnchorHash))
			if idx == 0 && rec.AnchorHash != GenesisHash {
				rep.PreviousSegmentMissing = true
				msg += "; previous segment not in this journal"
			}

			rep.Findings = append(rep.Findings, Finding{Index: idx, Seq: seq, Code: CodeRestart, Message: msg})
			switch {
			case rec.PrevHash != rec.AnchorHash:
				rep.add(idx, seq, CodeChainBreak, "prev_hash differs from anchor_hash on a restart")
			case idx > 0 && rec.AnchorHash != prev:
				rep.add(idx, seq, CodeChainBreak, fmt.Sprintf("anchor_hash %s does not continue the previous record %s", shortHash(rec.AnchorHash), shortHash(prev)))
			}
		} else {
			if rec.PrevHash != prev {
				rep.add(idx, seq, CodeChainBreak, fmt.Sprintf("prev_hash %s, expected %s (record removed, inserted or reordered)", shortHash(rec.PrevHash), shortHash(prev)))
			}
			if idx > 0 && (sequenceExhausted || rec.Seq != expectedSeq) {
				rep.add(idx, seq, CodeSeqGap, fmt.Sprintf("seq %d, expected %d", rec.Seq, expectedSeq))
			}
		}

		switch {
		case rec.Signature != nil:
			rep.Signed = true
			if pub != nil {
				if err := VerifySignature(pub, rec.ChainHash, rec.Signature); err != nil {
					rep.add(idx, seq, CodeSignatureInvalid, err.Error())
				} else {
					rep.SignaturesChecked++
				}
			}
		case pub != nil:
			// Asked to check signatures, an unsigned record cannot pass: a
			// journal rewritten without signatures would otherwise verify
			// with the operator's key.
			rep.Unsigned++
			rep.add(idx, seq, CodeSignatureInvalid, "record is not signed")
		}

		prev = rec.ChainHash
		expectedSeq = rec.Seq + 1
		sequenceExhausted = rec.Seq == maxSequence
	}
	if err := sc.Err(); err != nil {
		return rep, err
	}
	return rep, nil
}

func rejectDuplicateJSONMembers(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok || delim != '{' {
		return nil
	}
	return inspectJSONObject(dec)
}

func inspectJSONObject(dec *json.Decoder) error {
	seen := make(map[string]struct{})
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("invalid JSON object member name")
		}
		if _, exists := seen[key]; exists {
			return fmt.Errorf("duplicate JSON member %q", key)
		}
		seen[key] = struct{}{}
		if err := inspectJSONValue(dec); err != nil {
			return err
		}
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('}') {
		return fmt.Errorf("invalid JSON object")
	}
	return nil
}

func inspectJSONArray(dec *json.Decoder) error {
	for dec.More() {
		if err := inspectJSONValue(dec); err != nil {
			return err
		}
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token != json.Delim(']') {
		return fmt.Errorf("invalid JSON array")
	}
	return nil
}

func inspectJSONValue(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return inspectJSONObject(dec)
	case '[':
		return inspectJSONArray(dec)
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
}

// schemaProblems checks the structural rules of trail.evidence/1 that do not
// need the chain state.
func schemaProblems(raw rawRecord, rec *Record) []string {
	var out []string
	if _, legacy := raw["schema_version"]; legacy && raw["schema"] == nil {
		return []string{"pre-release TrailTransfer envelope (schema_version); not a trail.evidence/1 record, see docs/MIGRATION.md"}
	}
	out = append(out, nullMemberProblems(raw)...)
	for _, k := range requiredKeys {
		if _, ok := raw[k]; !ok {
			out = append(out, "missing member "+k)
		}
	}
	if len(out) > 0 {
		return out
	}
	var unknown []string
	for key := range raw {
		if !knownRecordMember(key) {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	for _, key := range unknown {
		out = append(out, fmt.Sprintf("unknown member %q", key))
	}
	for _, object := range []string{"producer", "time", "actor", "policy", "signature", "redaction", "anchor"} {
		out = append(out, unknownTypedObjectMembers(raw[object], object)...)
	}
	for _, required := range []struct {
		object  string
		members []string
	}{
		{object: "producer", members: []string{"kind", "id", "version"}},
		{object: "redaction", members: []string{"fields", "method"}},
		{object: "anchor", members: []string{"kind", "ref"}},
	} {
		if _, present := raw[required.object]; present {
			out = append(out, requiredTypedObjectMemberProblems(raw[required.object], required.object, required.members...)...)
		}
	}
	if rec.Schema != Schema {
		out = append(out, fmt.Sprintf("schema %q, expected %q", rec.Schema, Schema))
	}
	if !producerKinds[rec.Producer.Kind] {
		out = append(out, fmt.Sprintf("producer.kind %q is not a known kind", rec.Producer.Kind))
	}
	if rec.Producer.ID == "" {
		out = append(out, "producer.id is empty")
	}
	if rec.Anchor != nil && !anchorKinds[rec.Anchor.Kind] {
		out = append(out, fmt.Sprintf("anchor.kind %q is not a known kind", rec.Anchor.Kind))
	}
	if rec.StreamID == "" {
		out = append(out, "stream_id is empty")
	}
	for name, h := range map[string]string{"prev_hash": rec.PrevHash, "content_hash": rec.ContentHash, "chain_hash": rec.ChainHash, "policy.hash": rec.Policy.Hash} {
		if !hashPattern.MatchString(h) {
			out = append(out, name+" is not sha256:<64 hex>")
		}
	}
	if !eventTypePattern.MatchString(rec.EventType) {
		out = append(out, fmt.Sprintf("event_type %q is not <domain>.<noun>.<verb>", rec.EventType))
	}
	if _, present := raw["profile"]; present && !profilePattern.MatchString(rec.Profile) {
		out = append(out, fmt.Sprintf("profile %q is not <name>/<major>", rec.Profile))
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.Time.RecordedAt); err != nil || !strings.HasSuffix(rec.Time.RecordedAt, "Z") {
		out = append(out, "time.recorded_at is not RFC 3339 UTC")
	}
	if !timeSources[rec.Time.Source] {
		out = append(out, fmt.Sprintf("time.source %q is not a known source", rec.Time.Source))
	}
	if !actorAuths[rec.Actor.Auth] {
		out = append(out, fmt.Sprintf("actor.auth %q is not a known level", rec.Actor.Auth))
	}
	if rec.Policy.ID == "" || rec.Policy.Version == "" {
		out = append(out, "policy.id and policy.version are required")
	}
	if _, present := raw["chain_restart"]; present && !rec.ChainRestart {
		out = append(out, "chain_restart must be true when present")
	}
	if rec.ChainRestart && !hashPattern.MatchString(rec.AnchorHash) {
		out = append(out, "chain_restart without a valid anchor_hash")
	}
	if !rec.ChainRestart && rec.AnchorHash != "" {
		out = append(out, "anchor_hash present without chain_restart")
	}
	if rec.Signature != nil {
		if rec.Signature.Alg != "ed25519" || rec.Signature.KeyID == "" || rec.Signature.Sig == "" {
			out = append(out, "signature must carry alg ed25519, key_id and sig")
		}
	}
	return out
}

func nullMemberProblems(raw rawRecord) []string {
	var out []string
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key != "payload" && isJSONNull(raw[key]) {
			out = append(out, fmt.Sprintf("member %q must not be null", key))
		}
	}
	if context, present := raw["context"]; present {
		var members map[string]json.RawMessage
		if err := json.Unmarshal(context, &members); err != nil || members == nil {
			out = append(out, "member \"context\" must be an object")
		}
	}
	for _, object := range []string{"producer", "time", "actor", "policy", "signature", "redaction", "anchor"} {
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw[object], &members); err != nil {
			continue
		}
		nestedKeys := make([]string, 0, len(members))
		for key := range members {
			nestedKeys = append(nestedKeys, key)
		}
		sort.Strings(nestedKeys)
		for _, key := range nestedKeys {
			if isJSONNull(members[key]) {
				out = append(out, fmt.Sprintf("member %q in %s must not be null", key, object))
			}
		}
	}
	return out
}

func requiredTypedObjectMemberProblems(raw json.RawMessage, object string, required ...string) []string {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil || members == nil {
		return nil
	}
	var problems []string
	for _, member := range required {
		if _, present := members[member]; !present {
			problems = append(problems, fmt.Sprintf("missing member %q in %s", member, object))
		}
	}
	return problems
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func knownRecordMember(key string) bool {
	switch key {
	case "schema", "producer", "stream_id", "seq", "prev_hash", "event_type",
		"time", "actor", "policy", "payload", "content_hash", "chain_hash",
		"chain_restart", "anchor_hash", "signature", "correlation_id", "job_id",
		"decision_id", "context", "redaction", "anchor", "profile":
		return true
	default:
		return false
	}
}

func unknownTypedObjectMembers(raw json.RawMessage, object string) []string {
	if len(raw) == 0 {
		return nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return nil
	}
	var unknown []string
	for member := range members {
		if !knownTypedObjectMember(object, member) {
			unknown = append(unknown, member)
		}
	}
	sort.Strings(unknown)
	problems := make([]string, 0, len(unknown))
	for _, member := range unknown {
		problems = append(problems, fmt.Sprintf("unknown member %q in %s", member, object))
	}
	return problems
}

func knownTypedObjectMember(object, member string) bool {
	switch object {
	case "producer":
		return member == "kind" || member == "id" || member == "version"
	case "time":
		return member == "recorded_at" || member == "occurred_at" || member == "read_at" || member == "source"
	case "actor":
		return member == "auth" || member == "id" || member == "roles"
	case "policy":
		return member == "id" || member == "version" || member == "hash" || member == "status" || member == "kind"
	case "signature":
		return member == "alg" || member == "key_id" || member == "sig"
	case "redaction":
		return member == "fields" || member == "method"
	case "anchor":
		return member == "kind" || member == "ref"
	default:
		return false
	}
}

func (r *VerifyReport) add(index int, seq int64, code, msg string) {
	r.OK = false
	r.Findings = append(r.Findings, Finding{Index: index, Seq: seq, Code: code, Message: msg})
}

func shortHash(h string) string {
	if len(h) > 19 {
		return h[:19] + "…"
	}
	return h
}
