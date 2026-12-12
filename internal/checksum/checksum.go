// Package checksum defines the checksum algorithm used by packfs metadata
// and data-plane commands.
package checksum

import (
	"encoding/hex"
	"hash"

	"lukechampine.com/blake3"
)

const (
	// Algorithm is the checksum algorithm recorded in dataset metadata and
	// arcset.json.
	Algorithm = "blake3"
	// Size is the checksum size in bytes (BLAKE3-256).
	Size = 32
)

// New returns a new BLAKE3-256 hasher.
func New() hash.Hash { return blake3.New(Size, nil) }

// Sum256 returns the BLAKE3-256 digest of p.
func Sum256(p []byte) [Size]byte { return blake3.Sum256(p) }

// Hex returns the lowercase hex BLAKE3-256 digest of p.
func Hex(p []byte) string {
	sum := Sum256(p)
	return hex.EncodeToString(sum[:])
}
