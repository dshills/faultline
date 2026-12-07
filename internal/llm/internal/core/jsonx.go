package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Limits on the candidate search in ExtractJSON, so pathological output
// cannot cause unbounded work.
const (
	maxFences          = 32 // fenced blocks examined
	maxFenceEnds       = 16 // closing-fence positions tried per block
	maxBraceCandidates = 64 // '{' positions tried in the prose scan
)

// ExtractJSON returns the JSON object contained in a model's text output. It
// accepts, in order of preference: a bare object; the first Markdown code
// fence (```json or ```) whose body is an object; or the first complete
// object found by scanning the text from each '{'. Output that is valid
// JSON but not an object (an array, a string, ...), bare or as the only kind
// of JSON in fences, is rejected rather than mined for an embedded object.
func ExtractJSON(text string) (string, error) {
	s := strings.TrimSpace(text)
	if s == "" {
		return "", fmt.Errorf("%w: empty output", ErrInvalidResponse)
	}
	// A bare object wins even if its strings contain ``` sequences.
	if isObject(s) {
		return s, nil
	}
	if json.Valid([]byte(s)) {
		return "", fmt.Errorf("%w: output is JSON but not an object", ErrInvalidResponse)
	}
	obj, nonObject := fencedObject(s)
	if obj != "" {
		return obj, nil
	}
	if nonObject {
		return "", fmt.Errorf("%w: fenced output is JSON but not an object", ErrInvalidResponse)
	}
	if obj := scanObject(s); obj != "" {
		return obj, nil
	}
	return "", fmt.Errorf("%w: output is not a JSON object", ErrInvalidResponse)
}

// fencedObject returns the body of the first fenced block that is a JSON
// object. nonObject reports whether some block held valid JSON that is not
// an object.
func fencedObject(s string) (obj string, nonObject bool) {
	rest := s
	for range maxFences {
		open := strings.Index(rest, "```")
		if open < 0 {
			return "", nonObject
		}
		after := rest[open+3:]
		nl := strings.IndexByte(after, '\n')
		if nl < 0 {
			return "", nonObject
		}
		info := strings.TrimSpace(after[:nl])
		body := after[nl+1:]
		if strings.ContainsAny(info, " {`") {
			// Not an opening fence; continue after it.
			rest = after
			continue
		}
		// Try each later ``` as the closing fence (nearest first), so that
		// objects whose strings contain ``` still parse; an unterminated
		// fence runs to the end of the text.
		ends := fenceEnds(body)
		for _, e := range ends {
			cand := strings.TrimSpace(body[:e])
			if isObject(cand) {
				return cand, false
			}
			if json.Valid([]byte(cand)) {
				nonObject = true
			}
		}
		if len(ends) == 0 || ends[0] == len(body) {
			return "", nonObject
		}
		rest = body[ends[0]+3:]
	}
	return "", nonObject
}

// fenceEnds returns candidate end offsets of a fence body: the positions of
// subsequent ``` markers, or len(body) when there are none.
func fenceEnds(body string) []int {
	var ends []int
	for off := 0; len(ends) < maxFenceEnds; {
		i := strings.Index(body[off:], "```")
		if i < 0 {
			break
		}
		ends = append(ends, off+i)
		off += i + 3
	}
	if len(ends) == 0 {
		ends = append(ends, len(body))
	}
	return ends
}

// scanObject returns the first complete JSON object that starts at a '{'
// in s, trying at most maxBraceCandidates start positions.
func scanObject(s string) string {
	off := 0
	for range maxBraceCandidates {
		i := strings.IndexByte(s[off:], '{')
		if i < 0 {
			return ""
		}
		start := off + i
		dec := json.NewDecoder(strings.NewReader(s[start:]))
		var obj map[string]json.RawMessage
		if dec.Decode(&obj) == nil {
			return s[start : start+int(dec.InputOffset())]
		}
		off = start + 1
	}
	return ""
}

func isObject(s string) bool {
	if !strings.HasPrefix(s, "{") {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(s))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return false
	}
	// Reject trailing data after the object.
	return strings.TrimSpace(s[dec.InputOffset():]) == ""
}
