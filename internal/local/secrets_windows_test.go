package local

import "testing"

func TestLegacySecretEncoding(t *testing.T) {
	if got, err := decodeUTF16([]byte{'a', 0, 0xE9, 0, 0x3D, 0xD8, 0x00, 0xDE}); err != nil || got != "aé😀" {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := decodeUTF16(encodeUTF16("aé😀")); err != nil || got != "aé😀" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := decodeUTF16([]byte{1}); err == nil {
		t.Fatal("odd length accepted")
	}
}
