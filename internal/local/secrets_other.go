//go:build !windows

package local

import "github.com/zalando/go-keyring"

// legacySecret: elsewhere both keyring libraries use the same service and
// account names.
func legacySecret(service, reference string) (string, error) {
	return keyring.Get(service, reference)
}

func setLegacySecret(service, reference, secret string) error {
	return keyring.Set(service, reference, secret)
}

func deleteLegacySecret(service, reference string) error { return keyring.Delete(service, reference) }
