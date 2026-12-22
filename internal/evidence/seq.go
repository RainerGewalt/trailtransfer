package evidence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// MaxSeq is the largest seq a record may carry: the uint64 range, written as
// "18446744073709551615". A stream that reaches it can only continue with a
// restart.
const MaxSeq = ^uint64(0)

// seqPattern is the canonical decimal form of seq (trail-evidence SPEC.md
// section 3.1): no sign, no leading zeros, no fraction or exponent.
var seqPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// parseSeqJSON returns the value of a raw seq member. Format 0.2 writes a
// decimal string ("7"); format 0.1, which TrailTransfer 0.2.0 and earlier
// wrote, a JSON number (7). Both must have the canonical form and fit uint64,
// and the value is read from the literal, never through a float. The readers
// that need only the position use it: restart recovery and the journal scan.
// Verification is done by the reference verifier, see Verify.
func parseSeqJSON(raw json.RawMessage) (uint64, error) {
	t := bytes.TrimSpace(raw)
	text := string(t)
	if len(t) > 0 && t[0] == '"' {
		if err := json.Unmarshal(t, &text); err != nil {
			return 0, fmt.Errorf("seq %s is not a string: %w", t, err)
		}
	}
	if seqPattern.MatchString(text) {
		if v, err := strconv.ParseUint(text, 10, 64); err == nil {
			return v, nil
		}
	}
	return 0, fmt.Errorf("seq %s is not a canonical decimal within the uint64 range", t)
}

// optionalSeq decodes a seq member that may be absent; absent reads as 0, as
// it always did for the journal scan.
type optionalSeq uint64

func (s *optionalSeq) UnmarshalJSON(b []byte) error {
	v, err := parseSeqJSON(b)
	if err != nil {
		return err
	}
	*s = optionalSeq(v)
	return nil
}
