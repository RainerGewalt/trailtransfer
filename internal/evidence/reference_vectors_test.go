package evidence

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	reference "github.com/RainerGewalt/trail-evidence/go/evidence"
)

// The official vectors of the specification (trail-evidence
// testdata/vectors.json) checked against TrailTransfer's own sealing code:
// its canonicalisation and hash functions, its record type as it is written to
// the journal, and its signer. The verifier is the reference library; the
// sealing side is not, so these vectors are what ties it to the specification.
//
// Seal() itself cannot reproduce a vector as a whole: it fixes producer.kind
// to transfer-worker, stream_id to the producer id and the form of seq, and
// the vectors use other producers.

type referenceVector struct {
	Name                 string          `json:"name"`
	Record               json.RawMessage `json:"record"`
	ExpectedPayloadJCS   string          `json:"expected_payload_jcs"`
	ExpectedContentHash  string          `json:"expected_content_hash"`
	ExpectedCoreJCS      string          `json:"expected_core_jcs"`
	ExpectedChainHash    string          `json:"expected_chain_hash"`
	ExpectedValid        bool            `json:"expected_valid"`
	ExpectedState        string          `json:"expected_state"`
	ExpectedProfileState string          `json:"expected_profile_state"`
}

type referenceVectors struct {
	TestKey struct {
		Seed  string `json:"seed_hex"`
		KeyID string `json:"key_id"`
	} `json:"test_key"`
	Vectors []referenceVector `json:"vectors"`
}

func loadReferenceVectors(t *testing.T) referenceVectors {
	t.Helper()
	dir := os.Getenv("TRAIL_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "trail-evidence")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "testdata", "vectors.json"))
	if err != nil {
		if os.Getenv("CI") == "true" || os.Getenv("TRAIL_EVIDENCE_DIR") != "" {
			t.Fatalf("the trail-evidence checkout is required: %v", err)
		}
		t.Skip("trail-evidence not checked out next to this repository; set TRAIL_EVIDENCE_DIR")
	}
	var v referenceVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Vectors) == 0 {
		t.Fatal("no vectors")
	}
	return v
}

func TestHashingMatchesEveryReferenceVector(t *testing.T) {
	for _, v := range loadReferenceVectors(t).Vectors {
		t.Run(v.Name, func(t *testing.T) {
			var raw rawRecord
			if err := json.Unmarshal(v.Record, &raw); err != nil {
				t.Fatal(err)
			}
			jcsPayload, err := canonicalizeJSON(raw["payload"])
			if err != nil {
				t.Fatal(err)
			}
			if string(jcsPayload) != v.ExpectedPayloadJCS {
				t.Errorf("payload JCS\n got %s\nwant %s", jcsPayload, v.ExpectedPayloadJCS)
			}
			if got, err := ContentHashOf(raw["payload"]); err != nil || got != v.ExpectedContentHash {
				t.Errorf("content_hash %s %v, want %s", got, err, v.ExpectedContentHash)
			}
			// The expected values are the correct ones; an invalid vector's
			// record carries the defect.
			raw["content_hash"], _ = json.Marshal(v.ExpectedContentHash)
			core, err := CoreJCS(raw)
			if _, hasSeq := raw["seq"]; !hasSeq {
				if err == nil {
					t.Error("a core without seq must be refused")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(core) != v.ExpectedCoreJCS {
				t.Errorf("core JCS\n got %s\nwant %s", core, v.ExpectedCoreJCS)
			}
			if got, err := ChainHashOf(raw); err != nil || got != v.ExpectedChainHash {
				t.Errorf("chain_hash %s %v, want %s", got, err, v.ExpectedChainHash)
			}
		})
	}
}

// A valid vector, read into TrailTransfer's record type and written back the
// way Seal writes a record, has to keep its hashes and its state: the type
// must not lose, rename or re-type a member.
func TestRecordTypeRoundTripsTheReferenceVectors(t *testing.T) {
	// Vectors the sealer cannot produce by design.
	notSealable := map[string]string{
		"seq-legacy-integer": "seq is always written as a decimal string",
	}
	checked, skipped := 0, 0
	for _, v := range loadReferenceVectors(t).Vectors {
		if !v.ExpectedValid {
			continue
		}
		if why, ok := notSealable[v.Name]; ok {
			t.Logf("%s: not sealable: %s", v.Name, why)
			skipped++
			continue
		}
		checked++
		t.Run(v.Name, func(t *testing.T) {
			var rec Record
			if err := json.Unmarshal(v.Record, &rec); err != nil {
				t.Fatal(err)
			}
			got, err := rec.computeChainHash()
			if err != nil || got != v.ExpectedChainHash {
				t.Fatalf("chain_hash %s %v, want %s", got, err, v.ExpectedChainHash)
			}
			line, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			check := reference.CheckRecord(line)
			if check.State != v.ExpectedState || check.ProfileState != v.ExpectedProfileState {
				t.Fatalf("state %s / %s, want %s / %s: %+v\n%s",
					check.State, check.ProfileState, v.ExpectedState, v.ExpectedProfileState, check.Findings, line)
			}
		})
	}
	if checked == 0 || skipped != len(notSealable) {
		t.Fatalf("checked %d, skipped %d of %d", checked, skipped, len(notSealable))
	}
}

func TestSignerMatchesTheReferenceSignature(t *testing.T) {
	v := loadReferenceVectors(t)
	seed, err := hex.DecodeString(v.TestKey.Seed)
	if err != nil {
		t.Fatal(err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	signer := &Signer{priv: priv, keyID: KeyID(priv.Public().(ed25519.PublicKey))}
	if signer.ID() != v.TestKey.KeyID {
		t.Fatalf("key_id %s, want %s", signer.ID(), v.TestKey.KeyID)
	}
	signed := 0
	for _, vec := range v.Vectors {
		var rec Record
		if json.Unmarshal(vec.Record, &rec) != nil || rec.Signature == nil {
			continue
		}
		signed++
		// Ed25519 is deterministic, so the bytes must be the same.
		if got := signer.sign(vec.ExpectedChainHash); *got != *rec.Signature {
			t.Errorf("%s: signature %+v, want %+v", vec.Name, *got, *rec.Signature)
		}
	}
	if signed == 0 {
		t.Fatal("no signed vector")
	}
}
