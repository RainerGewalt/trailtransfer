package evidence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	reference "github.com/RainerGewalt/trail-evidence/go/evidence"
)

// With a public key, verify adds two rules to the reference verifier. Without
// a key the report is the reference's, unchanged.
//
// The specification does not check a record that names another schema, and it
// accepts a restart anchored at genesis anywhere. Both let lines into a signed
// journal that the holder of the key never put there: foreign lines, and
// copies of genuine records, whose signatures still verify. So under a key a
// journal is also invalid when
//
//   - AllowIncomplete would accept a record outside the scope of the
//     verifier, whose signature cannot be checked (signature_invalid;
//     without the flag such a record fails the journal anyway), or
//   - a record repeats the chain_hash of an earlier one (chain_break). A
//     chain_hash commits to stream, seq, time and content, so a journal holds
//     each record once.

// recordHashes notes the chain_hash of every line that passes through it, by
// line number as the reference verifier counts: from 1, blank lines included.
type recordHashes struct {
	pending []byte
	line    int
	byLine  map[int]string
}

func (h *recordHashes) Write(p []byte) (int, error) {
	n := len(p)
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			h.pending = append(h.pending, p...)
			return n, nil
		}
		h.pending = append(h.pending, p[:i]...)
		h.flush()
		p = p[i+1:]
	}
}

// flush ends the current line. The last line of a journal may lack its ending.
func (h *recordHashes) flush() {
	h.line++
	var rec struct {
		ChainHash string `json:"chain_hash"`
	}
	if json.Unmarshal(h.pending, &rec) == nil && rec.ChainHash != "" {
		if h.byLine == nil {
			h.byLine = map[int]string{}
		}
		h.byLine[h.line] = rec.ChainHash
	}
	h.pending = h.pending[:0]
}

// applyKeyRules turns the records that the two rules refuse into invalid ones,
// keeping the report consistent: state, counts, findings and verdict.
func applyKeyRules(rep *reference.Report, hashes *recordHashes) {
	first := map[string]int{} // chain_hash to the index of its first record
	added := false
	for i := range rep.Results {
		res := &rep.Results[i]
		var class, message string
		switch res.State {
		case reference.StateInvalid:
			continue
		case reference.StateOutsideScope:
			if !rep.AllowIncomplete {
				continue
			}
			class = CodeSignatureInvalid
			message = "signature not checked: the record is outside the scope of this verifier"
			rep.States.OutsideScope--
		default:
			hash, ok := hashes.byLine[res.Line]
			if !ok {
				continue
			}
			earlier, repeated := first[hash]
			if !repeated {
				first[hash] = res.Index
				continue
			}
			class = CodeChainBreak
			message = fmt.Sprintf("repeats record #%d (same chain_hash): a journal holds each record once", earlier)
			if res.State == reference.StateUnknown {
				rep.States.Unknown--
			} else {
				rep.States.Valid--
			}
		}
		res.State = reference.StateInvalid
		rep.States.Invalid++
		rep.Errors++
		rep.Findings = append(rep.Findings, reference.Finding{
			Index: res.Index, Line: res.Line, StreamID: res.StreamID, Seq: res.Seq,
			Class: class, Severity: reference.SeverityError, Message: message,
		})
		added = true
	}
	if added {
		slices.SortStableFunc(rep.Findings, func(a, b reference.Finding) int { return a.Index - b.Index })
		rep.Verdict = reference.VerdictInvalid
		rep.OK = false
	}
}
