package backend

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"

	"github.com/zalando/go-keyring"
)

const (
	errCredentials = cmdError("credentials.unavailable")

	credentialService = "dev.lowbloat.lownotes.v6"
	// Where v0.5 keeps its secrets. Read only: its own settings still name them.
	legacyCredentialService = "dev.lowbloat.lownotes"
)

// secretStore holds secrets under immutable references: a changed secret gets a
// new reference, so settings and secrets can never disagree halfway.
type secretStore interface {
	Get(reference string) (string, error)
	Put(reference, secret string) error
	Delete(reference string) error
}

// credentials is replaced in tests, which must not touch the real store.
var credentials secretStore = &systemStore{cache: map[string]string{}}

// systemStore is the Windows Credential Manager, the macOS Keychain or the
// Linux Secret Service.
type systemStore struct {
	mu    sync.Mutex
	cache map[string]string
}

func (s *systemStore) Get(reference string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if secret, ok := s.cache[reference]; ok {
		return secret, nil
	}
	secret, err := keyring.Get(credentialService, reference)
	if errors.Is(err, keyring.ErrNotFound) {
		secret, err = legacySecret(legacyCredentialService, reference)
	}
	if err != nil {
		return "", err
	}
	s.cache[reference] = secret
	return secret, nil
}

func (s *systemStore) Put(reference, secret string) error {
	if err := keyring.Set(credentialService, reference, secret); err != nil {
		return err
	}
	if saved, err := keyring.Get(credentialService, reference); err != nil || saved != secret {
		return errCredentials
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[reference] = secret
	return nil
}

func (s *systemStore) Delete(reference string) error {
	s.mu.Lock()
	delete(s.cache, reference)
	s.mu.Unlock()
	if err := keyring.Delete(credentialService, reference); !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}

// secretSlots lists every secret in the settings, by the slot names v0.5 uses.
func (s *AppSettings) secretSlots() map[string]*string {
	slots := map[string]*string{"mcp:token": &s.Mcp.Token}
	for i := range s.Vaults {
		slots["vault:"+s.Vaults[i].ID+":identity"] = &s.Vaults[i].SecretKey
		slots["vault:"+s.Vaults[i].ID+":pairing"] = &s.Vaults[i].PairingToken
	}
	for i := range s.Ai.Providers {
		slots["ai:"+s.Ai.Providers[i].ID] = &s.Ai.Providers[i].APIKey
	}
	for i := range s.WebSearch.Sources {
		slots["web:"+s.WebSearch.Sources[i].ID] = &s.WebSearch.Sources[i].APIKey
	}
	return slots
}

// hydrate reads the referenced secrets into memory.
func (s *AppSettings) hydrate() {
	s.unavailable = map[string]bool{}
	for slot, value := range s.secretSlots() {
		reference, ok := s.CredentialRefs[slot]
		if !ok {
			continue
		}
		secret, err := credentials.Get(reference)
		if err != nil {
			slog.Warn("credentials: a saved secret is unavailable", "slot", slot, "error", err)
			s.unavailable[slot] = true
		}
		*value = secret
	}
	for i := range s.Vaults {
		id := s.Vaults[i].ID
		s.Vaults[i].CredentialsLocked = s.unavailable["vault:"+id+":identity"] || s.unavailable["vault:"+id+":pairing"]
	}
	s.CredentialError = ""
	if len(s.unavailable) > 0 {
		s.CredentialError = string(errCredentials)
	}
}

// storeSecrets returns a copy that is safe to write, and the references it no
// longer uses. s is unchanged, so a failure loses nothing.
func (s *AppSettings) storeSecrets() (public AppSettings, stale []string, err error) {
	public = s.clone()
	refs := map[string]string{}
	var created []string
	for slot, value := range public.secretSlots() {
		reference, saved := s.CredentialRefs[slot]
		switch {
		case *value == "":
			if saved && s.unavailable[slot] {
				refs[slot] = reference
			}
			continue
		case saved:
			if current, err := credentials.Get(reference); err == nil && current == *value {
				refs[slot] = reference
				*value = ""
				continue
			}
		}
		reference = newReference()
		created = append(created, reference)
		if err := credentials.Put(reference, *value); err != nil {
			slog.Error("credentials: could not save a secret", "slot", slot, "error", err)
			for _, reference := range created {
				_ = credentials.Delete(reference)
			}
			return AppSettings{}, nil, errCredentials
		}
		refs[slot] = reference
		*value = ""
	}
	for slot, reference := range s.CredentialRefs {
		if refs[slot] != reference {
			stale = append(stale, reference)
		}
	}
	public.CredentialRefs = refs
	public.CredentialStorageVersion = 1
	public.CredentialError = ""
	for i := range public.Vaults {
		public.Vaults[i].CredentialsLocked = false
	}
	return public, stale, nil
}

// clone copies the settings deeply, secrets included.
func (s *AppSettings) clone() AppSettings {
	var copied AppSettings
	data, err := json.Marshal(s)
	if err == nil {
		err = json.Unmarshal(data, &copied)
	}
	if err != nil {
		panic(err) // plain data: cannot fail
	}
	copied.unavailable, copied.file = s.unavailable, s.file
	return copied
}

func newReference() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return "v1-" + hex.EncodeToString(id[:])
}
