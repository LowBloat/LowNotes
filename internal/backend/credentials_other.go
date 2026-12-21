//go:build !windows

package backend

import "github.com/zalando/go-keyring"

// legacySecret: elsewhere both keyring libraries use the same service and
// account names.
func legacySecret(service, reference string) (string, error) {
	return keyring.Get(service, reference)
}
