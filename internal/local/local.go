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

const (
	secretService = "dev.lowbloat.lownotes.v6"
	// Where v0.5 keeps its secrets. Read only: its own settings still name them.
	legacySecretService = "dev.lowbloat.lownotes"
)

var errSecret = errors.New("the secret could not be kept or read")

// ConfigDir is LOWNOTES_CONFIG_DIR, or a per-user folder separate from the
// Rust app's so the experiment never rewrites its settings.
func ConfigDir() string {
	if dir := os.Getenv("LOWNOTES_CONFIG_DIR"); dir != "" {
		return dir
	}
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "lowbloat", "lownotes-v6-go", "config")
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
	secret, err := keyring.Get(secretService, reference)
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
	if err := keyring.Set(secretService, reference, secret); err != nil {
		return err
	}
	if saved, err := keyring.Get(secretService, reference); err != nil || saved != secret {
		return errSecret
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
	if err := keyring.Delete(secretService, reference); !errors.Is(err, keyring.ErrNotFound) {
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
