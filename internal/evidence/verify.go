package evidence

import (
	"crypto/ed25519"
	"io"
	"os"
	"strings"

	reference "github.com/RainerGewalt/trail-evidence/go/evidence"
)

// Verification is done by the reference verifier of the Trail Evidence Record
// specification, the Go module of the trail-evidence repository. TrailTransfer
// seals records with its own code and reads them back with that library, so
// `trailtransfer verify` and `trail-evidence verify` report the same record
// states, findings, verdict and exit code by construction.

// Finding classes (trail-evidence SPEC.md section 6.2). The first six put a
// record into state invalid, the others are notices.
const (
	CodeSchemaInvalid    = reference.ClassSchemaInvalid
	CodeHashMismatch     = reference.ClassHashMismatch
	CodeChainBreak       = reference.ClassChainBreak
	CodeSeqMismatch      = reference.ClassSeqMismatch
	CodeSignatureInvalid = reference.ClassSignatureInvalid
	CodeProfileInvalid   = reference.ClassProfileInvalid

	CodeSeqGap           = reference.ClassSeqGap
	CodeOutsideScope     = reference.ClassOutsideScope
	CodeProfileUnknown   = reference.ClassProfileUnknown
	CodeRestart          = reference.ClassRestart
	CodeAfterUnknown     = reference.ClassAfterUnknown
	CodeLegacyIntegerSeq = reference.ClassLegacyIntegerSeq
	CodeNumberPrecision  = reference.ClassNumberPrecision
)

// Finding is one observation about one record.
type Finding = reference.Finding

// VerifyOptions say what a journal has to show to pass. None of them changes
// the state of a record.
type VerifyOptions struct {
	// PublicKey, when set, verifies every signature, and every record must
	// carry one: a journal rewritten without signatures must not pass a check
	// against the operator's key. A record outside the scope of the verifier
	// is not checked, so it is not accepted then, also with AllowIncomplete.
	PublicKey ed25519.PublicKey
	// AllowIncomplete accepts records in state unknown or outside_scope.
	AllowIncomplete bool
	// RequireKnownProfiles counts a record whose payload profile the verifier
	// does not know as incomplete.
	RequireKnownProfiles bool
}

// VerifyReport is the report of the reference verifier. Its JSON form is the
// one `trail-evidence verify --json` writes.
type VerifyReport struct {
	reference.Report
	// UncheckedUnderKey: a public key was given and the journal holds records
	// outside the scope of the verifier, whose signature it cannot check.
	// OK is false then.
	UncheckedUnderKey bool
}

// Count returns the number of findings of the given class.
func (r VerifyReport) Count(class string) int {
	n := 0
	for _, f := range r.Findings {
		if f.Class == class {
			n++
		}
	}
	return n
}

// PreviousSegmentMissing reports whether a stream begins with a restart that
// continues a segment the journal does not hold, so that the earlier records
// were not checked. The report says so only in the text of the restart
// notice.
func (r VerifyReport) PreviousSegmentMissing() bool {
	for _, f := range r.Findings {
		if f.Class == CodeRestart && strings.Contains(f.Message, "previous segment not in this journal") {
			return true
		}
	}
	return false
}

// ParsePublicKey reads an Ed25519 public key as the reference verifier does:
// a PEM file as keygen writes it, or 64 hex characters, in a file or given
// directly.
func ParsePublicKey(s string) (ed25519.PublicKey, error) { return reference.ParsePublicKey(s) }

// Verify checks an evidence journal; with pub, every record must be signed by
// that key. See VerifyWith.
func Verify(journalPath string, pub ed25519.PublicKey) (VerifyReport, error) {
	return VerifyWith(journalPath, VerifyOptions{PublicKey: pub})
}

// VerifyWith independently re-checks an evidence journal, following
// trail-evidence SPEC.md section 6. It needs nothing but the file and, for
// signatures, the public key. An error means that the journal could not be
// read to its end; the report then has no verdict.
//
// An unsigned chain detects modification, deletion and reordering. An actor
// who can rewrite the whole suffix of the journal can still forge a consistent
// chain; verifying with a public key closes that gap. Records cut off at the
// end of the journal need an anchor of the latest chain_hash outside it.
func VerifyWith(journalPath string, opts VerifyOptions) (VerifyReport, error) {
	f, err := os.Open(journalPath)
	if err != nil {
		return VerifyReport{}, err
	}
	defer f.Close()
	return verify(f, opts)
}

func verify(r io.Reader, opts VerifyOptions) (VerifyReport, error) {
	rep := VerifyReport{Report: reference.VerifyStream(r, reference.Options{
		PublicKey:            opts.PublicKey,
		RequireSignatures:    opts.PublicKey != nil,
		AllowIncomplete:      opts.AllowIncomplete,
		RequireKnownProfiles: opts.RequireKnownProfiles,
	})}
	// The one rule beyond the reference: the specification skips a record
	// that names another schema, its signature too. Accepting it under a key
	// would let such lines pass as part of a signed journal.
	if rep.UncheckedUnderKey = opts.PublicKey != nil && rep.States.OutsideScope > 0; rep.UncheckedUnderKey {
		rep.OK = false
	}
	return rep, rep.Err()
}
