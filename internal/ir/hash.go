package ir

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
)

// CanonicalJSON returns the hash input of t (§6.1): the canonical JSON
// (§6.3.3: sorted object keys, no insignificant whitespace) of the IR with
// every default made explicit — atomic, guard (true), terminal (false),
// omitted init (the type's zero value, see Type.ZeroLiteral), effect (""),
// description (""), empty lists, the full faults section with omitted actor
// and channel lists expanded. Declaration-ordered lists keep their order;
// type expressions are rendered canonically (TypeExpr.String) and refs as
// Ref.String. Expression text is hashed as written (minus trailing
// whitespace).
func CanonicalJSON(t *Twin) []byte {
	var b bytes.Buffer
	writeJSONForm(&b, buildForm(t, formOptions{explicit: true}), true, "")
	return b.Bytes()
}

// Hash returns ir_sha256: the lowercase hex sha256 of CanonicalJSON(t).
func Hash(t *Twin) string {
	sum := sha256.Sum256(CanonicalJSON(t))
	return hex.EncodeToString(sum[:])
}

// HashBytes returns the lowercase hex sha256 of raw bytes, as recorded in
// `sources.*.sha256`.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SourceHash returns the sha256 of the raw bytes of the file at path.
func SourceHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("hash source %s: %w", path, err)
	}
	return HashBytes(data), nil
}
