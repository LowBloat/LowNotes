package backend

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lownotes/internal/p2p"
)

// memoryStore stands in for the system credential store.
type memoryStore struct {
	mu     sync.Mutex
	values map[string]string
	locked bool
}

func (m *memoryStore) Get(reference string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if secret, ok := m.values[reference]; ok && !m.locked {
		return secret, nil
	}
	return "", errors.New("unavailable")
}
func (m *memoryStore) Put(reference, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return errors.New("locked")
	}
	m.values[reference] = secret
	return nil
}
func (m *memoryStore) Delete(reference string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, reference)
	return nil
}
func (m *memoryStore) lock(locked bool) { m.mu.Lock(); m.locked = locked; m.mu.Unlock() }
func (m *memoryStore) snapshot() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.values)
}

var store = &memoryStore{values: map[string]string{}}

func TestMain(m *testing.M) {
	credentials = store // tests never reach the system credential store
	flush = func(*os.File) error { return nil }
	os.Exit(m.Run())
}

type eventHost struct {
	fakeHost
	events chan p2p.Event
}

func (h *eventHost) Emit(_ string, data any) {
	if event, ok := data.(p2p.Event); ok {
		h.events <- event
	}
}

func (h *eventHost) await(t *testing.T, kind string) p2p.Event {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event := <-h.events:
			if event.Type == kind {
				return event
			}
		case <-timeout:
			t.Fatalf("no %s event", kind)
		}
	}
}

// onlineApp has its own settings folder; reload opens the same one again.
func onlineApp(t *testing.T) (app *App, host *eventHost, reload func() *App) {
	t.Helper()
	t.Setenv("LOWNOTES_NO_NETWORK", "")
	config := t.TempDir()
	open := func() *App {
		t.Setenv("LOWNOTES_CONFIG_DIR", config)
		return New(host)
	}
	host = &eventHost{events: make(chan p2p.Event, 64)}
	app = open()
	call(t, app, "create_vault", map[string]any{"pathStr": filepath.Join(t.TempDir(), "Vault")})
	app.StartNetwork(p2p.BindLoopback)
	t.Cleanup(app.StopNetwork)
	return app, host, open
}

func TestSecretsStayOutOfTheSettingsFile(t *testing.T) {
	app, _, reload := onlineApp(t)
	vault := app.settings.Vaults[0]
	data, err := os.ReadFile(settingsFile())
	if err != nil {
		t.Fatal(err)
	}
	if vault.SecretKey == "" || strings.Contains(string(data), vault.SecretKey) || strings.Contains(string(data), vault.PairingToken) {
		t.Fatal("the settings file holds a secret")
	}
	if got := reload().settings.Vaults[0]; got.SecretKey != vault.SecretKey || got.PairingToken != vault.PairingToken {
		t.Fatal("the identity changed after a restart")
	}

	// A replaced secret stays only while the backup of the settings names it.
	before := len(store.snapshot())
	call(t, app, "network_regenerate_pair_code", nil)
	if len(store.snapshot()) != before+1 {
		t.Fatal("the backup names a secret that is gone")
	}
	call(t, app, "save_theme", map[string]any{"theme": "sepia"})
	if app.settings.Vaults[0].PairingToken == vault.PairingToken || len(store.snapshot()) != before {
		t.Fatalf("token kept, or %d entries became %d", before, len(store.snapshot()))
	}

	// A locked store must not replace the identity or lose its reference.
	store.lock(true)
	defer store.lock(false)
	locked := reload()
	locked.StartNetwork(p2p.BindLoopback)
	if locked.network.Load() != nil || !locked.settings.Vaults[0].CredentialsLocked || locked.settings.CredentialError == "" {
		t.Fatal("went online without its identity")
	}
	call(t, locked, "save_theme", map[string]any{"theme": "dark"})
	if e := callErr(locked, "retry_credentials", nil); e != "credentials.unavailable" {
		t.Fatalf("retry: %q", e)
	}
	store.lock(false)
	call(t, locked, "retry_credentials", nil)
	defer locked.StopNetwork()
	if locked.network.Load() == nil || locked.settings.Vaults[0].SecretKey != vault.SecretKey {
		t.Fatal("the identity did not come back")
	}
}

func TestDamagedSettingsKeepTheIdentity(t *testing.T) {
	app, _, reload := onlineApp(t)
	call(t, app, "network_regenerate_pair_code", nil)
	vault := app.settings.Vaults[0]
	call(t, app, "save_theme", map[string]any{"theme": "dark"})
	takeNotices()
	for _, damage := range []string{"", "{\"vaults\": [", "null", strings.Repeat("\x00", 512)} {
		must0(t, os.WriteFile(settingsFile(), []byte(damage), 0o600))
		got := reload()
		if len(got.settings.Vaults) != 1 || got.settings.Vaults[0].SecretKey != vault.SecretKey || got.settings.Vaults[0].PairingToken != vault.PairingToken {
			t.Fatalf("%.20q: the identity is lost", damage)
		}
		if notices := takeNotices(); len(notices) != 1 || !notices[0].Recovered {
			t.Fatalf("%.20q: %v", damage, notices)
		}
	}
	kept, _ := filepath.Glob(filepath.Join(ConfigDir(), ".settings.json.corrupt-*"))
	if len(kept) != 4 {
		t.Fatalf("%d damaged files kept aside", len(kept))
	}

	// Without a backup either, the defaults must not replace what is left.
	must0(t, os.WriteFile(settingsFile(), []byte("damaged"), 0o600))
	must0(t, os.WriteFile(backupPath(settingsFile()), []byte("damaged too"), 0o600))
	broken := reload()
	if e := callErr(broken, "save_theme", map[string]any{"theme": "dark"}); e != "storage.corrupt" {
		t.Fatalf("%q", e)
	}
	if data, _ := os.ReadFile(settingsFile()); string(data) != "damaged" {
		t.Fatal("the damaged settings were replaced")
	}
	if notices := takeNotices(); len(notices) != 1 || notices[0].Recovered {
		t.Fatalf("%v", notices)
	}
}

func TestSecretsLeaveTheBackupOfOldSettings(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	secret := p2p.NewSecretKey()
	old := defaultSettings()
	old.Vaults = []VaultConfig{{ID: "v", Path: t.TempDir(), SecretKey: secret, PairingToken: "token"}}
	must0(t, os.WriteFile(settingsFile(), mustJSON(old), 0o600))
	settings := loadSettings()
	must0(t, settings.save())
	files, _ := filepath.Glob(filepath.Join(ConfigDir(), "*"))
	if len(files) != 2 {
		t.Fatal(files)
	}
	for _, file := range files {
		if data, _ := os.ReadFile(file); strings.Contains(string(data), secret) {
			t.Errorf("%s holds a secret", filepath.Base(file))
		}
	}
}

func must0(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnsavableSecretChangesNothing(t *testing.T) {
	app, _, _ := onlineApp(t)
	token := app.settings.Vaults[0].PairingToken
	before, _ := os.ReadFile(settingsFile())
	entries := len(store.snapshot())
	store.lock(true)
	defer store.lock(false)
	if e := callErr(app, "network_regenerate_pair_code", nil); e != "credentials.unavailable" {
		t.Fatalf("%q", e)
	}
	after, _ := os.ReadFile(settingsFile())
	if string(before) != string(after) || app.settings.Vaults[0].PairingToken != token || len(store.snapshot()) != entries {
		t.Fatal("a failed save changed the settings")
	}
}

func TestAppsPairThroughCommands(t *testing.T) {
	a, hostA, reloadA := onlineApp(t)
	b, hostB, _ := onlineApp(t)
	var info p2p.PairInfo
	_ = json.Unmarshal(mustJSON(call(t, a, "network_get_pair_info", nil)), &info)
	if e := callErr(b, "network_request_pair", map[string]any{"pairCode": "nope"}); e != "errors.invalidPairCode" {
		t.Fatalf("%q", e)
	}
	call(t, b, "network_get_pair_info", nil) // waits for the endpoint
	call(t, b, "network_request_pair", map[string]any{"pairCode": info.PairCode})
	request := hostA.await(t, "PairRequested")
	call(t, a, "network_answer_pair", map[string]any{"requestId": request.RequestID, "accept": true})
	hostA.await(t, "PairApproved")
	hostB.await(t, "PairApproved")

	peers := reloadA().settings.Vaults[0].Peers
	if len(peers) != 1 || peers[0].EndpointID != request.RequestID {
		t.Fatalf("saved peers: %+v", peers)
	}
	state := string(mustJSON(call(t, a, "get_app_state", nil)))
	for _, secret := range []string{a.settings.Vaults[0].SecretKey, peers[0].Ticket} {
		if strings.Contains(state, secret) {
			t.Fatal("a secret reached the interface")
		}
	}
	call(t, a, "network_remove_peer", map[string]any{"endpointId": request.RequestID})
	if len(a.settings.Vaults[0].Peers) != 0 {
		t.Fatal("the peer stayed")
	}
}

func TestVaultChangeMovesTheNetwork(t *testing.T) {
	app, _, _ := onlineApp(t)
	first := app.network.Load().VaultID()
	call(t, app, "create_vault", map[string]any{"pathStr": filepath.Join(t.TempDir(), "Second")})
	second := app.network.Load().VaultID()
	if first == second {
		t.Fatal("still on the first vault")
	}
	entries := len(store.snapshot())
	call(t, app, "forget_vault", map[string]any{"vaultId": second})
	call(t, app, "save_theme", map[string]any{"theme": "dark"}) // the backup named them
	if app.network.Load().VaultID() != first || len(store.snapshot()) != entries-2 {
		t.Fatalf("network or secrets kept: %d of %d entries", len(store.snapshot()), entries)
	}
	call(t, app, "forget_vault", map[string]any{"vaultId": first})
	if e := callErr(app, "network_request_pair", map[string]any{"pairCode": "x"}); app.network.Load() != nil || e == "" {
		t.Fatal("online without a vault")
	}
}
