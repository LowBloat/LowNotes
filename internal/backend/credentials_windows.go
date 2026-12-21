package backend

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"

	"github.com/danieljoos/wincred"
	"github.com/zalando/go-keyring"
)

// legacySecret reads an entry of the Rust keyring crate, whose target name and
// encoding differ from go-keyring's.
func legacySecret(service, reference string) (string, error) {
	entry, err := wincred.GetGenericCredential(reference + "." + service)
	if errors.Is(err, wincred.ErrElementNotFound) {
		return "", keyring.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return decodeUTF16(entry.CredentialBlob)
}

func decodeUTF16(blob []byte) (string, error) {
	if len(blob)%2 != 0 {
		return "", errCredentials
	}
	units := make([]uint16, len(blob)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(blob[2*i:])
	}
	return string(utf16.Decode(units)), nil
}
