package p2p

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode"
)

const (
	pairCodePrefix     = "LOWNOTES2"
	maxDeviceNameChars = 64
)

// Peer is a paired device, as saved in settings.json.
type Peer struct {
	Name       string `json:"name"`
	EndpointID string `json:"endpoint_id"`
	Ticket     string `json:"ticket"`
}

// Invite is what a pair code carries.
type Invite struct {
	Peer      Peer   `json:"peer"`
	Token     string `json:"token"`
	VaultID   string `json:"vault_id"`
	VaultName string `json:"vault_name"`
}

type pairRequest struct {
	Token     string `json:"token"`
	Requester Peer   `json:"requester"`
}

type pairDecision struct {
	Accepted  bool  `json:"accepted"`
	Responder *Peer `json:"responder"`
}

func EncodePairCode(invite Invite) (string, error) {
	data, err := json.Marshal(invite)
	if err != nil {
		return "", err
	}
	return pairCodePrefix + "_" + base64.RawURLEncoding.EncodeToString(data), nil
}

func DecodePairCode(code string) (Invite, error) {
	var invite Invite
	body, ok := strings.CutPrefix(strings.TrimSpace(code), pairCodePrefix)
	if !ok {
		return invite, ErrInvalidPairCode
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(body, "_"))
	if err != nil || json.Unmarshal(data, &invite) != nil {
		return Invite{}, ErrInvalidPairCode
	}
	// The ticket is what gets dialed, so it must be the device the code names.
	if id, err := ticketID(invite.Peer.Ticket); err != nil || id != invite.Peer.EndpointID {
		return Invite{}, ErrInvalidPairCode
	}
	return invite, nil
}

// NewPairingToken is the 128-bit secret that makes a pair code single-use.
func NewPairingToken() string {
	var token [16]byte
	_, _ = rand.Read(token[:])
	return base64.RawURLEncoding.EncodeToString(token[:])
}

// NewSecretKey is a vault's Ed25519 seed in the encoding settings use.
func NewSecretKey() string {
	var seed [32]byte
	_, _ = rand.Read(seed[:])
	return base64.RawURLEncoding.EncodeToString(seed[:])
}

func DecodeSecretKey(encoded string) ([32]byte, error) {
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return [32]byte{}, Error("errors.invalidSecretKey")
	}
	if len(data) != 32 {
		return [32]byte{}, Error("errors.invalidKeySize")
	}
	return [32]byte(data), nil
}

// tokensMatch hashes both sides so neither length nor prefix leaks by timing.
func tokensMatch(presented, expected string) bool {
	a, b := sha256.Sum256([]byte(presented)), sha256.Sum256([]byte(expected))
	return expected != "" && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// authenticated is a peer's description of itself, reduced to what the
// connection proves: the id is the connection's, the ticket must name it, and
// the display name is bounded.
func authenticated(remoteID string, claimed Peer) (Peer, bool) {
	if id, err := ticketID(claimed.Ticket); err != nil || id != remoteID {
		return Peer{}, false
	}
	name := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(claimed.Name)))
	if len(name) == 0 {
		name = []rune(remoteID)[:10]
	}
	if len(name) > maxDeviceNameChars {
		name = name[:maxDeviceNameChars]
	}
	return Peer{Name: string(name), EndpointID: remoteID, Ticket: claimed.Ticket}, true
}
