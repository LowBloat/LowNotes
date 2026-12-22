package backend

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"slices"

	"lownotes/internal/local"
	"lownotes/internal/p2p"
)

// Field names mirror AppSettings in src-tauri/src/config.rs (v0.5.4), so a
// settings.json written by either app reads in the other.

type PeerConfig = p2p.Peer

type VaultConfig struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Path             string       `json:"path"`
	SecretKey        string       `json:"secret_key"`
	PairingToken     string       `json:"pairing_token"`
	Peers            []PeerConfig `json:"peers"`
	CollapsedFolders []string     `json:"collapsed_folders"`
	Missing          bool         `json:"missing,omitempty"`
	// Its secrets exist but the credential store did not return them.
	CredentialsLocked bool `json:"credentials_locked,omitempty"`
}

type AiProviderConfig struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	BaseURL       string `json:"base_url"`
	APIKey        string `json:"api_key"`
	SelectedModel string `json:"selected_model"`
	IsCustom      bool   `json:"is_custom"`
	HasAPIKey     bool   `json:"has_api_key,omitempty"`
}

type AiSettings struct {
	ActiveProviderID string             `json:"active_provider_id"`
	Providers        []AiProviderConfig `json:"providers"`
	AutoLinkNotes    bool               `json:"auto_link_notes"`
}

type WebSearchSourceConfig struct {
	ID        string `json:"id"`
	Enabled   bool   `json:"enabled"`
	APIKey    string `json:"api_key"`
	HasAPIKey bool   `json:"has_api_key,omitempty"`
}

type WebSearchSettings struct {
	Sources      []WebSearchSourceConfig `json:"sources"`
	SearxngURL   string                  `json:"searxng_url"`
	OptInApplied bool                    `json:"opt_in_applied"`
}

// defaultPalette has the colours of the logo.
const defaultPalette = "lownotes"

type ThemePalettesSettings struct {
	ActivePaletteID string            `json:"active_palette_id"`
	CustomPalettes  []json.RawMessage `json:"custom_palettes"`
	// Until v0.5 the default was "lowbloat", saved without having been chosen.
	LogoDefaultApplied bool `json:"logo_default_applied"`
}

type ImageUploadSettings struct {
	Provider            string `json:"provider"`
	LocalDefaultApplied bool   `json:"local_default_applied"`
	ImgurClientID       string `json:"imgur_client_id"`
}

type McpSettings struct {
	Enabled  bool     `json:"enabled"`
	VaultIDs []string `json:"vault_ids"`
	// The AI apps that the user allowed or refused.
	Clients []McpClient `json:"clients"`
	Token   string      `json:"token"`
}

type AppSettings struct {
	CredentialStorageVersion uint8                 `json:"credential_storage_version"`
	CredentialRefs           map[string]string     `json:"credential_refs"`
	CredentialError          string                `json:"credential_error"`
	DeviceName               string                `json:"device_name"`
	Theme                    string                `json:"theme"`
	ThemePalettes            ThemePalettesSettings `json:"theme_palettes"`
	ViewMode                 string                `json:"view_mode"`
	LineWrapping             bool                  `json:"line_wrapping"`
	LoadRemoteImages         bool                  `json:"load_remote_images"`
	Language                 string                `json:"language"`
	ActiveVaultID            *string               `json:"active_vault_id"`
	Vaults                   []VaultConfig         `json:"vaults"`
	Ai                       AiSettings            `json:"ai"`
	WebSearch                WebSearchSettings     `json:"web_search"`
	ImageUpload              ImageUploadSettings   `json:"image_upload"`
	HasSeenWelcome           bool                  `json:"has_seen_welcome"`
	UpdateCheck              bool                  `json:"update_check"`
	CloseToTray              bool                  `json:"close_to_tray"`
	ContextMenu              bool                  `json:"context_menu"`
	SkippedVersion           string                `json:"skipped_version"`
	Mcp                      McpSettings           `json:"mcp"`

	// Slots whose saved secret could not be read; their references are kept.
	unavailable map[string]bool
	file        string // where these settings were loaded from
	// The saved settings could not be read: these are the defaults, and must
	// not replace them.
	unread error
}

func defaultAi() AiSettings {
	p := func(id, name, url, model string) AiProviderConfig {
		return AiProviderConfig{ID: id, Name: name, BaseURL: url, SelectedModel: model}
	}
	return AiSettings{
		ActiveProviderID: "ollama",
		Providers: []AiProviderConfig{
			p("ollama", "Ollama (Local)", "http://localhost:11434/v1", "qwen2.5:1.5b"),
			p("openai", "OpenAI", "https://api.openai.com/v1", "gpt-4o-mini"),
			p("openrouter", "OpenRouter", "https://openrouter.ai/api/v1", "meta-llama/llama-3.3-70b-instruct:free"),
			p("groq", "Groq", "https://api.groq.com/openai/v1", "llama-3.3-70b-versatile"),
			p("lmstudio", "LM Studio (Local)", "http://localhost:1234/v1", "local-model"),
		},
	}
}

func defaultWebSearch() WebSearchSettings {
	ids := []string{"firecrawl", "keenable", "exa", "duckduckgo", "searxng", "brave", "parallel"}
	sources := make([]WebSearchSourceConfig, 0, len(ids))
	for _, id := range ids {
		sources = append(sources, WebSearchSourceConfig{ID: id, Enabled: id == "duckduckgo"})
	}
	return WebSearchSettings{Sources: sources, SearxngURL: "https://search.lumy.live/", OptInApplied: true}
}

func defaultSettings() AppSettings {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "LowNotes Device"
	}
	return AppSettings{
		CredentialRefs: map[string]string{},
		DeviceName:     host,
		Theme:          "light",
		ThemePalettes:  ThemePalettesSettings{ActivePaletteID: defaultPalette, CustomPalettes: []json.RawMessage{}, LogoDefaultApplied: true},
		ViewMode:       "split",
		LineWrapping:   true,
		Vaults:         []VaultConfig{},
		Ai:             defaultAi(),
		WebSearch:      defaultWebSearch(),
		ImageUpload:    ImageUploadSettings{Provider: "local", LocalDefaultApplied: true},
		UpdateCheck:    true,
		CloseToTray:    true,
		Mcp:            McpSettings{VaultIDs: []string{}, Clients: []McpClient{}},
	}
}

// ConfigDir is where the settings are.
func ConfigDir() string { return local.ConfigDir() }

func settingsFile() string { return local.SettingsFile() }

func loadSettings() AppSettings {
	settings := defaultSettings()
	settings.file = settingsFile()
	data, err := readValidated(settings.file, validSettings)
	if err != nil {
		slog.Error("settings: the saved ones cannot be read", "error", err)
		reportRecovery(settings.file, false)
		settings.unread = err
		return settings
	}
	if data == nil {
		return settings
	}
	settings.ThemePalettes.LogoDefaultApplied = false
	// Unmarshal over the defaults: missing fields keep the Rust defaults.
	_ = json.Unmarshal(data, &settings)
	if settings.CredentialRefs == nil {
		settings.CredentialRefs = map[string]string{}
	}
	settings.hydrate()
	if settings.Vaults == nil {
		settings.Vaults = []VaultConfig{}
	}
	settings.ImageUpload.normalize()
	settings.Ai.normalize()
	settings.WebSearch.normalize()
	settings.ThemePalettes.normalize()
	return settings
}

// normalize gives the new default, once, to who has the old one. Who chooses that
// again keeps it.
func (s *ThemePalettesSettings) normalize() {
	if s.ActivePaletteID == "" || !s.LogoDefaultApplied && s.ActivePaletteID == "lowbloat" {
		s.ActivePaletteID = defaultPalette
	}
	s.LogoDefaultApplied = true
}

func validSettings(data []byte) bool {
	var settings *AppSettings
	return json.Unmarshal(data, &settings) == nil && settings != nil
}

// secretsNamedIn lists the references in a settings file, if it is readable.
func secretsNamedIn(path string) (refs map[string]string, plaintext bool) {
	var settings AppSettings
	if data, err := readFile(path); err != nil || json.Unmarshal(data, &settings) != nil {
		return nil, false
	}
	return settings.CredentialRefs, settings.CredentialStorageVersion == 0
}

// save moves new secrets to the credential store, then writes the settings
// with references in their place. The previous settings stay as a backup.
func (s *AppSettings) save() error {
	if s.unread != nil {
		return s.unread
	}
	if _, err := readValidated(s.file, validSettings); err != nil {
		return err
	}
	replaced, _ := secretsNamedIn(backupPath(s.file))
	public, err := s.storeSecrets()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(public, "", "  ")
	if err != nil {
		return err
	}
	if err := writeValidated(s.file, data, validSettings); err != nil {
		return err
	}
	s.CredentialRefs = public.CredentialRefs
	s.CredentialStorageVersion = public.CredentialStorageVersion
	backup, plaintext := secretsNamedIn(backupPath(s.file))
	if plaintext {
		// Old settings with the secrets in them, now in the credential store.
		if err := writeAtomic(backupPath(s.file), data); err != nil {
			slog.Error("settings: the backup still has secrets", "error", err)
		}
		backup = public.CredentialRefs
	}
	// Only once neither the settings nor their backup name them.
	kept := slices.AppendSeq(slices.Collect(maps.Values(public.CredentialRefs)), maps.Values(backup))
	for _, reference := range replaced {
		if !slices.Contains(kept, reference) {
			_ = credentials.Delete(reference)
		}
	}
	return nil
}

func (s *AppSettings) activeVault() *VaultConfig {
	if s.ActiveVaultID == nil {
		return nil
	}
	for i := range s.Vaults {
		if s.Vaults[i].ID == *s.ActiveVaultID {
			return &s.Vaults[i]
		}
	}
	return nil
}

func (v VaultConfig) forFrontend() VaultConfig {
	public := v
	public.Missing = false
	public.SecretKey = ""
	public.PairingToken = ""
	public.Peers = append([]PeerConfig{}, v.Peers...)
	for i := range public.Peers {
		public.Peers[i].Ticket = ""
	}
	if public.CollapsedFolders == nil {
		public.CollapsedFolders = []string{}
	}
	if info, err := os.Stat(v.Path); err != nil || !info.IsDir() {
		public.Missing = true
	}
	return public
}

// forFrontend is a copy without secrets, like AppSettings::for_frontend.
func (s AppSettings) forFrontend() AppSettings {
	public := s
	public.CredentialRefs = map[string]string{}
	public.Vaults = make([]VaultConfig, len(s.Vaults))
	for i, v := range s.Vaults {
		public.Vaults[i] = v.forFrontend()
	}
	public.Ai.Providers = append([]AiProviderConfig{}, s.Ai.Providers...)
	for i := range public.Ai.Providers {
		public.Ai.Providers[i].HasAPIKey = public.Ai.Providers[i].APIKey != ""
		public.Ai.Providers[i].APIKey = ""
	}
	public.WebSearch.Sources = append([]WebSearchSourceConfig{}, s.WebSearch.Sources...)
	for i := range public.WebSearch.Sources {
		public.WebSearch.Sources[i].HasAPIKey = public.WebSearch.Sources[i].APIKey != ""
		public.WebSearch.Sources[i].APIKey = ""
	}
	public.Mcp.Token = ""
	return public
}

func newVaultID() string {
	buf := make([]byte, 18)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
