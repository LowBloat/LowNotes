package backend

import (
	"log/slog"
	"os"
	"slices"
	"time"

	"lownotes/internal/p2p"
)

const errP2PNotStarted = cmdError("errors.p2pNotStarted")

// StartNetwork connects the active vault, now and whenever another one is
// opened. Without this call, as in tests, the app stays offline.
func (a *App) StartNetwork(bind p2p.BindFunc) {
	if os.Getenv("LOWNOTES_NO_NETWORK") != "" {
		return
	}
	a.netMu.Lock()
	a.bind = bind
	a.netMu.Unlock()
	a.restartNetwork()
}

// StopNetwork closes the endpoint before the app exits.
func (a *App) StopNetwork() {
	a.netMu.Lock()
	defer a.netMu.Unlock()
	a.bind = nil
	a.stopNetworkLocked()
}

func (a *App) stopNetworkLocked() {
	if service := a.network.Swap(nil); service != nil {
		service.Stop()
	}
}

// restartNetwork follows a change of the active vault. The previous endpoint
// closes first: two may not share an identity.
func (a *App) restartNetwork() {
	a.netMu.Lock()
	defer a.netMu.Unlock()
	if a.bind == nil {
		return
	}
	vault, deviceName, ok := a.networkVault()
	a.stopNetworkLocked()
	if !ok {
		return
	}
	secret, err := p2p.DecodeSecretKey(vault.SecretKey)
	if err != nil {
		slog.Error("p2p: invalid vault identity", "error", err)
		return
	}
	a.network.Store(p2p.Start(p2p.Options{
		Identity: p2p.Identity{
			DeviceName: deviceName, SecretKey: secret, VaultID: vault.ID, VaultName: vault.Name,
		},
		Token: vault.PairingToken,
		Peers: vault.Peers,
		Store: a,
		Vault: &syncedVault{app: a, vault: a.open(vault.Path, vault.ID), vaultID: vault.ID, device: p2p.EndpointID(secret)},
		Emit:  a.host.Emit,
		Bind:  a.bind,
	}))
}

// broadcastNote sends a changed note to the paired devices of its vault.
func (a *App) broadcastNote(vaultID, path string) {
	if service := a.network.Load(); service != nil && service.VaultID() == vaultID {
		service.BroadcastNote(path)
	}
}

// syncNow tells the paired devices about a structural change.
func (a *App) syncNow(vaultID string) {
	if service := a.network.Load(); service != nil && service.VaultID() == vaultID {
		service.SyncNow()
	}
}

// networkVault returns the active vault with an identity that is already saved:
// one that would not survive a restart must never go online.
func (a *App) networkVault() (VaultConfig, string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	vault := a.settings.activeVault()
	if vault == nil || vault.CredentialsLocked {
		return VaultConfig{}, "", false
	}
	_, keyErr := p2p.DecodeSecretKey(vault.SecretKey)
	if keyErr != nil || vault.PairingToken == "" {
		previous := *vault
		if keyErr != nil {
			vault.SecretKey = p2p.NewSecretKey()
		}
		if vault.PairingToken == "" {
			vault.PairingToken = p2p.NewPairingToken()
		}
		if err := a.settings.save(); err != nil {
			slog.Error("p2p: could not save the vault identity", "error", err)
			*vault = previous
			a.settings.CredentialError = string(errCredentials)
			return VaultConfig{}, "", false
		}
	}
	copied := *vault
	copied.Peers = slices.Clone(vault.Peers)
	return copied, a.settings.DeviceName, true
}

// service runs a command that needs the network.
func (a *App) service(run func(s *p2p.Service) error) (any, error) {
	service := a.network.Load()
	if service == nil {
		return nil, errP2PNotStarted
	}
	return nil, run(service)
}

func (a *App) pairInfo() *p2p.PairInfo {
	if service := a.network.Load(); service != nil {
		return service.PairInfo()
	}
	return nil
}

// waitPairInfo gives a starting endpoint two seconds to have a code.
func (a *App) waitPairInfo() *p2p.PairInfo {
	for range 40 {
		if info := a.pairInfo(); info != nil || a.network.Load() == nil {
			return info
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}

func (s *AppSettings) vault(id string) *VaultConfig {
	for i := range s.Vaults {
		if s.Vaults[i].ID == id {
			return &s.Vaults[i]
		}
	}
	return nil
}

// SavePeer implements p2p.Store.
func (a *App) SavePeer(vaultID string, peer PeerConfig) error {
	_, err := a.update(func(s *AppSettings) error {
		vault := s.vault(vaultID)
		if vault == nil {
			return cmdError("errors.vaultNotFound")
		}
		for i := range vault.Peers {
			if vault.Peers[i].EndpointID == peer.EndpointID {
				vault.Peers[i] = peer
				return nil
			}
		}
		vault.Peers = append(vault.Peers, peer)
		return nil
	})
	return err
}

// RotateToken implements p2p.Store.
func (a *App) RotateToken(vaultID string) (string, error) {
	token := p2p.NewPairingToken()
	_, err := a.update(func(s *AppSettings) error {
		vault := s.vault(vaultID)
		if vault == nil {
			return cmdError("errors.vaultNotFound")
		}
		vault.PairingToken = token
		return nil
	})
	return token, err
}

func (a *App) regeneratePairCode() (any, error) {
	return a.service(func(service *p2p.Service) error {
		token, err := a.RotateToken(service.VaultID())
		if err == nil {
			service.SetToken(token)
		}
		return err
	})
}

func (a *App) removePeer(endpointID string) (any, error) {
	var peers []PeerConfig
	var vaultID string
	if _, err := a.update(func(s *AppSettings) error {
		vault := s.activeVault()
		if vault == nil {
			return cmdError("errors.noActiveVault")
		}
		peers = slices.DeleteFunc(slices.Clone(vault.Peers), func(p PeerConfig) bool { return p.EndpointID == endpointID })
		vault.Peers, vaultID = peers, vault.ID
		return nil
	}); err != nil {
		return nil, err
	}
	if service := a.network.Load(); service != nil && service.VaultID() == vaultID {
		service.SetPeers(peers)
	}
	return nil, nil
}
