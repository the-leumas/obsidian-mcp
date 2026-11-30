package vault

import (
	"crypto/sha256"
	"encoding/hex"
)

// ContentHash returns a stable, short content hash for a note body.
//
// The hash lets a caller verify that what it read is still what it cited: read
// a note, hash it, and compare the hash before quoting it or editing against
// it. A mismatch means the note changed underneath the reader.
func ContentHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}
