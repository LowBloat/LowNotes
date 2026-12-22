package backend

import (
	"encoding/hex"
	"testing"

	"lukechampine.com/blake3"
)

// Official BLAKE3 test vector for the empty input; state file names depend on it.
func TestBlake3Vector(t *testing.T) {
	sum := blake3.Sum256(nil)
	if hex.EncodeToString(sum[:]) != "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262" {
		t.Fatal(hex.EncodeToString(sum[:]))
	}
}
