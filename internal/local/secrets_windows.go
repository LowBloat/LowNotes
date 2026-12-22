package local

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

// setLegacySecret writes the entry that v0.5 would, so that going back to it works.
func setLegacySecret(service, reference, secret string) error {
	entry := wincred.NewGenericCredential(reference + "." + service)
	entry.UserName = reference
	entry.Persist = wincred.PersistEnterprise
	entry.CredentialBlob = encodeUTF16(secret)
	return entry.Write()
}

func deleteLegacySecret(service, reference string) error {
	entry := wincred.NewGenericCredential(reference + "." + service)
	err := entry.Delete()
	if errors.Is(err, wincred.ErrElementNotFound) {
		return keyring.ErrNotFound
	}
	return err
}

func encodeUTF16(text string) []byte {
	var blob []byte
	for _, unit := range utf16.Encode([]rune(text)) {
		blob = binary.LittleEndian.AppendUint16(blob, unit)
	}
	return blob
}

func decodeUTF16(blob []byte) (string, error) {
	if len(blob)%2 != 0 {
		return "", errSecret
	}
	units := make([]uint16, len(blob)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(blob[2*i:])
	}
	return string(utf16.Decode(units)), nil
}
