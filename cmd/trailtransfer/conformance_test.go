package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The conformance test runs `trailtransfer verify` over every journal that the
// trail-evidence repository publishes with an expected result, and compares
// verdict, exit code, record states and findings with that file. It reads a
// checkout of trail-evidence: TRAIL_EVIDENCE_DIR, or a directory next to this
// repository.

type conformanceCase struct {
	File                 string   `json:"file"`
	PubKey               string   `json:"pubkey"`
	RequireSignatures    bool     `json:"require_signatures"`
	AllowIncomplete      bool     `json:"allow_incomplete"`
	RequireKnownProfiles bool     `json:"require_known_profiles"`
	Verdict              string   `json:"verdict"`
	OK                   bool     `json:"ok"`
	ExitCode             int      `json:"exit_code"`
	Records              int      `json:"records"`
	Restarts             int      `json:"restarts"`
	Findings             []expect `json:"findings"`
	States               []string `json:"states"`
	ProfileStates        []string `json:"profile_states"`
}

type expect struct {
	Index int    `json:"index"`
	Class string `json:"class"`
}

func trailEvidenceDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("TRAIL_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "trail-evidence")
	}
	if _, err := os.Stat(filepath.Join(dir, "testdata", "streams", "expected.json")); err != nil {
		if os.Getenv("CI") == "true" || os.Getenv("TRAIL_EVIDENCE_DIR") != "" {
			t.Fatalf("the trail-evidence checkout is required: %v", err)
		}
		t.Skip("trail-evidence not checked out next to this repository; set TRAIL_EVIDENCE_DIR")
	}
	return dir
}

func TestVerifyMatchesTheExpectedResultsOfTrailEvidence(t *testing.T) {
	root := trailEvidenceDir(t)
	for _, set := range []string{filepath.Join("testdata", "streams"), filepath.Join("examples", "tampered")} {
		dir := filepath.Join(root, set)
		raw, err := os.ReadFile(filepath.Join(dir, "expected.json"))
		if err != nil {
			t.Fatal(err)
		}
		var expected struct {
			Cases []conformanceCase `json:"cases"`
		}
		if err := json.Unmarshal(raw, &expected); err != nil {
			t.Fatal(err)
		}
		if len(expected.Cases) == 0 {
			t.Fatalf("%s holds no case", dir)
		}
		for _, c := range expected.Cases {
			args := []string{"verify", filepath.Join(dir, c.File), "--json"}
			if c.PubKey != "" {
				args = append(args, "--pubkey", filepath.Join(dir, c.PubKey))
			}
			if c.AllowIncomplete {
				args = append(args, "--allow-incomplete")
			}
			if c.RequireKnownProfiles {
				args = append(args, "--require-known-profiles")
			}
			t.Run(set+"/"+strings.Join(args[1:], " "), func(t *testing.T) {
				// The one deliberate difference: with a key, trailtransfer
				// always requires signatures.
				if c.PubKey != "" && !c.RequireSignatures && c.File == "signatures-stripped.jsonl" {
					out, code := runCLI(t, args...)
					if code != 1 || !strings.Contains(out, "record is not signed") {
						t.Fatalf("exit code %d, want 1 for unsigned records under a key:\n%s", code, out)
					}
					return
				}
				checkCase(t, c, args)
			})
		}
	}
}

func checkCase(t *testing.T, c conformanceCase, args []string) {
	t.Helper()
	out, code := runCLI(t, args...)
	var got struct {
		Verdict  string   `json:"verdict"`
		OK       bool     `json:"ok"`
		Records  int      `json:"records"`
		Restarts int      `json:"restarts"`
		Findings []expect `json:"findings"`
		Results  []struct {
			State        string `json:"state"`
			ProfileState string `json:"profile_state"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("exit code %d, no JSON report: %v\n%s", code, err, out)
	}
	if code != c.ExitCode || got.Verdict != c.Verdict || got.OK != c.OK || got.Records != c.Records || got.Restarts != c.Restarts {
		t.Errorf("verdict %s, ok %v, exit %d, %d records, %d restarts; want %s, %v, %d, %d, %d",
			got.Verdict, got.OK, code, got.Records, got.Restarts, c.Verdict, c.OK, c.ExitCode, c.Records, c.Restarts)
	}
	findings := []expect{}
	seen := map[expect]bool{}
	for _, f := range got.Findings {
		if !seen[f] {
			seen[f] = true
			findings = append(findings, f)
		}
	}
	if !reflect.DeepEqual(findings, c.Findings) {
		t.Errorf("findings %v, want %v", findings, c.Findings)
	}
	states, profileStates := []string{}, []string{}
	for _, r := range got.Results {
		states = append(states, r.State)
		profileStates = append(profileStates, r.ProfileState)
	}
	if !reflect.DeepEqual(states, c.States) || !reflect.DeepEqual(profileStates, c.ProfileStates) {
		t.Errorf("states %v / %v, want %v / %v", states, profileStates, c.States, c.ProfileStates)
	}
}
