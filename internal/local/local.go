// Package local has what the app and the bridge of AI apps both need: where the
// settings are and where the secrets they name are kept.
package local

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/zalando/go-keyring"
)

// Published is set by the linker in the builds for users
// (-X lownotes/internal/local.Published=yes), the app and the bridge alike. They
// take the place of v0.5: same folders, same secrets. The other builds keep apart
// from the LowNotes that the user works with.
var Published string

const (
	secretService = "dev.lowbloat.lownotes.v6"
	// Where v0.5 keeps its secrets. Only published builds write there.
	legacySecretService = "dev.lowbloat.lownotes"
)

var errSecret = errors.New("the secret could not be kept or read")

// ReplacesV05 says whether this LowNotes works with the settings of v0.5.
func ReplacesV05() bool { return Published != "" && os.Getenv("LOWNOTES_CONFIG_DIR") == "" }

// ConfigDir is where the settings are: LOWNOTES_CONFIG_DIR, the folder of v0.5 or
// one of its own.
func ConfigDir() string {
	if dir := os.Getenv("LOWNOTES_CONFIG_DIR"); dir != "" {
		return filepath.Clean(dir) // the MCP bridge finds the app by it
	}
	if ReplacesV05() {
		config, _ := v05Folders()
		return config
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "lowbloat", "lownotes-v6-go", "config")
}

// DataDir is where the conversations with the assistant and the data of the window
// are.
func DataDir() string {
	if ReplacesV05() {
		_, data := v05Folders()
		return data
	}
	return ConfigDir()
}

func SettingsFile() string { return filepath.Join(ConfigDir(), "settings.json") }

// BackupPath is where the previous version of a file is.
func BackupPath(path string) string { return path + ".bak" }

// Secrets is the Windows Credential Manager, the macOS Keychain or the
// Linux Secret Service.
type Secrets struct {
	mu    sync.Mutex
	cache map[string]string
}

func (s *Secrets) Get(reference string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if secret, ok := s.cache[reference]; ok {
		return secret, nil
	}
	var secret string
	err := error(keyring.ErrNotFound)
	if Published == "" {
		secret, err = keyring.Get(secretService, reference)
	}
	if errors.Is(err, keyring.ErrNotFound) {
		secret, err = legacySecret(legacySecretService, reference)
	}
	if err != nil {
		return "", err
	}
	s.keep(reference, secret)
	return secret, nil
}

func (s *Secrets) Put(reference, secret string) error {
	if Published != "" {
		if err := setLegacySecret(legacySecretService, reference, secret); err != nil {
			return err
		}
		if saved, err := legacySecret(legacySecretService, reference); err != nil || saved != secret {
			return errSecret
		}
	} else {
		if err := keyring.Set(secretService, reference, secret); err != nil {
			return err
		}
		if saved, err := keyring.Get(secretService, reference); err != nil || saved != secret {
			return errSecret
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keep(reference, secret)
	return nil
}

func (s *Secrets) Delete(reference string) error {
	s.mu.Lock()
	delete(s.cache, reference)
	s.mu.Unlock()
	remove := func() error { return keyring.Delete(secretService, reference) }
	if Published != "" {
		remove = func() error { return deleteLegacySecret(legacySecretService, reference) }
	}
	if err := remove(); !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}

func (s *Secrets) keep(reference, secret string) {
	if s.cache == nil {
		s.cache = map[string]string{}
	}
	s.cache[reference] = secret
}
