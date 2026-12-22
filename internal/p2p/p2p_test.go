package p2p

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// device is one side of a pairing with an in-memory store.
type device struct {
	*Service
	mu     sync.Mutex
	saved  []Peer
	notes  *memoryVault
	events chan Event
}

func (d *device) SavePeer(_ string, peer Peer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.saved = append(d.saved, peer)
	return nil
}
func (d *device) RotateToken(string) (string, error) { return NewPairingToken(), nil }

func (d *device) savedPeers() []Peer {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Peer{}, d.saved...)
}

func newDevice(t *testing.T, name string) *device {
	t.Helper()
	secret, err := DecodeSecretKey(NewSecretKey())
	if err != nil {
		t.Fatal(err)
	}
	identity := Identity{DeviceName: name, SecretKey: secret, VaultID: name, VaultName: name}
	return startDevice(t, identity, &memoryVault{notes: map[string]string{}})
}

func startDevice(t *testing.T, identity Identity, notes *memoryVault) *device {
	t.Helper()
	d := &device{events: make(chan Event, 1024), notes: notes}
	d.Service = Start(Options{
		Identity: identity,
		Token:    NewPairingToken(), Store: d, Vault: d.notes, Bind: BindLoopback,
		Emit: func(_ string, payload any) { d.events <- payload.(Event) },
	})
	t.Cleanup(d.Stop)
	d.await(t, "Ready")
	return d
}

func (d *device) await(t *testing.T, kind string) Event {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event := <-d.events:
			if event.Type == kind {
				return event
			}
		case <-timeout:
			t.Fatalf("no %s event", kind)
		}
	}
}

func (d *device) invite(t *testing.T) Invite {
	t.Helper()
	invite, err := DecodePairCode(d.PairInfo().PairCode)
	if err != nil {
		t.Fatal(err)
	}
	return invite
}

// stranger is an endpoint that follows no rules.
func stranger(t *testing.T, target *device, alpn ...string) (Transport, Conn, Stream) {
	t.Helper()
	alpn = append(alpn, alpnPair)
	secret, _ := DecodeSecretKey(NewSecretKey())
	transport, err := BindLoopback(context.Background(), secret, alpnPair)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transport.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	conn, err := transport.Dial(ctx, target.invite(t).Peer.Ticket, alpn[0])
	if err != nil {
		t.Fatal(err)
	}
	stream, err := conn.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return transport, conn, stream
}

func awaitClosed(t *testing.T, conn Conn) {
	t.Helper()
	select {
	case <-conn.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the connection stayed open")
	}
}

func TestPairingApprovesBothSidesAndSpendsTheCode(t *testing.T) {
	a, b, late := newDevice(t, "A"), newDevice(t, "B"), newDevice(t, "Late")
	used := a.invite(t)
	if err := b.RequestPair(used); err != nil {
		t.Fatal(err)
	}
	request := a.await(t, "PairRequested")
	if peer := request.Peer.(Peer); peer.Name != "B" || peer.EndpointID != b.PairInfo().EndpointID {
		t.Fatalf("requester: %+v", peer)
	}
	a.AnswerPair(request.RequestID, true)
	if peer := a.await(t, "PairApproved").Peer.(Peer); peer.Name != "B" {
		t.Fatalf("A approved %+v", peer)
	}
	if peer := b.await(t, "PairApproved").Peer.(Peer); peer.Name != "A" || peer.EndpointID != used.Peer.EndpointID {
		t.Fatalf("B approved %+v", peer)
	}
	if len(a.savedPeers()) != 1 || len(b.savedPeers()) != 1 {
		t.Fatalf("saved: %v %v", a.savedPeers(), b.savedPeers())
	}
	a.await(t, "Ready")
	if a.invite(t).Token == used.Token {
		t.Fatal("the token was not rotated")
	}
	if err := late.RequestPair(used); err != nil {
		t.Fatal(err)
	}
	if event := late.await(t, "Error"); event.Message != string(ErrPairRejected) {
		t.Fatalf("spent code: %+v", event)
	}
	// A device that is already paired gets a new answer without asking again.
	if err := b.RequestPair(used); err != nil {
		t.Fatal(err)
	}
	b.await(t, "PairApproved")
	select {
	case event := <-a.events:
		if event.Type == "PairRequested" {
			t.Fatal("asked again for a known device")
		}
	default:
	}
}

func TestPairingRejectedByTheUser(t *testing.T) {
	a, b := newDevice(t, "A"), newDevice(t, "B")
	invite := a.invite(t)
	_ = b.RequestPair(invite)
	a.AnswerPair(a.await(t, "PairRequested").RequestID, false)
	if event := b.await(t, "Error"); event.Message != string(ErrPairRejected) {
		t.Fatalf("%+v", event)
	}
	if len(a.savedPeers())+len(b.savedPeers()) != 0 || a.invite(t).Token != invite.Token {
		t.Fatal("a refusal changed something")
	}
}

func TestRequestsThatNeverReachTheUser(t *testing.T) {
	a := newDevice(t, "A")
	token := a.invite(t).Token
	other := newDevice(t, "Other")
	cases := map[string]func(self Peer) pairRequest{
		"wrong token":        func(self Peer) pairRequest { return pairRequest{Token: "x", Requester: self} },
		"empty token":        func(self Peer) pairRequest { return pairRequest{Requester: self} },
		"stolen identity":    func(Peer) pairRequest { return pairRequest{Token: token, Requester: other.invite(t).Peer} },
		"unreadable address": func(self Peer) pairRequest { self.Ticket = "x"; return pairRequest{Token: token, Requester: self} },
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			transport, _, stream := stranger(t, a)
			self := Peer{Name: "Eve", EndpointID: transport.ID(), Ticket: transport.Ticket()}
			if err := sendPacket(stream, "PairRequest", request(self)); err != nil {
				t.Fatal(err)
			}
			packet, err := recvPacket(stream, maxPacketBytes, 10*time.Second)
			var decision pairDecision
			if err != nil || unmarshal(packet, &decision) != nil || decision.Accepted || decision.Responder != nil {
				t.Fatalf("%+v %+v %v", packet, decision, err)
			}
			for len(a.events) > 0 {
				if event := <-a.events; event.Type == "PairRequested" {
					t.Fatal("the user was asked")
				}
			}
		})
	}
}

func TestUnknownDevicesAreCutOff(t *testing.T) {
	a := newDevice(t, "A")
	t.Run("sync packet", func(t *testing.T) {
		_, conn, stream := stranger(t, a)
		_ = sendPacket(stream, "Manifest", map[string]any{})
		awaitClosed(t, conn)
	})
	t.Run("oversized packet", func(t *testing.T) {
		_, conn, stream := stranger(t, a)
		_, _ = stream.Write(binary.BigEndian.AppendUint32(nil, maxUnauthenticatedPacketBytes+1))
		awaitClosed(t, conn)
	})
	t.Run("not JSON", func(t *testing.T) {
		_, conn, stream := stranger(t, a)
		_, _ = stream.Write([]byte{0, 0, 0, 2, 'h', 'i'})
		awaitClosed(t, conn)
	})
}

func TestResponderCannotClaimAnotherIdentity(t *testing.T) {
	b, victim := newDevice(t, "B"), newDevice(t, "Victim")
	secret, _ := DecodeSecretKey(NewSecretKey())
	evil, err := BindLoopback(context.Background(), secret, alpnPair)
	if err != nil {
		t.Fatal(err)
	}
	defer evil.Close()
	go func() {
		attempt, err := evil.Accept(context.Background())
		if err != nil {
			return
		}
		conn, err := attempt.Handshake(context.Background())
		if err != nil {
			return
		}
		stream, err := conn.AcceptStream(context.Background())
		if err != nil {
			return
		}
		_, _ = recvPacket(stream, maxPacketBytes, 10*time.Second)
		claimed := victim.invite(t).Peer
		_ = sendPacket(stream, "PairDecision", pairDecision{Accepted: true, Responder: &claimed})
	}()
	_ = b.RequestPair(Invite{Peer: Peer{EndpointID: evil.ID(), Ticket: evil.Ticket()}, Token: "t"})
	if event := b.await(t, "Error"); event.Message != string(ErrInvalidResponse) {
		t.Fatalf("%+v", event)
	}
	if len(b.savedPeers()) != 0 {
		t.Fatal("saved an unproven identity")
	}
}

func TestStopDoesNotWaitForTheUser(t *testing.T) {
	a, b := newDevice(t, "A"), newDevice(t, "B")
	_ = b.RequestPair(a.invite(t))
	a.await(t, "PairRequested")
	start := time.Now()
	a.Stop()
	b.Stop()
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if err := b.RequestPair(Invite{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("after stop: %v", err)
	}
}

func TestPairCodes(t *testing.T) {
	a := newDevice(t, "A")
	if err := a.RequestPair(a.invite(t)); !errors.Is(err, ErrInvalidPairCode) {
		t.Fatalf("own code: %v", err)
	}
	invite := a.invite(t)
	invite.Peer.EndpointID = newDevice(t, "B").PairInfo().EndpointID
	mismatched, _ := EncodePairCode(invite)
	for _, code := range []string{"", "LOWNOTES2", "LOWNOTES2_", "LOWNOTES2_!!", "LOWNOTES1_e30", "LOWNOTES2_e30", mismatched} {
		if _, err := DecodePairCode(code); !errors.Is(err, ErrInvalidPairCode) {
			t.Errorf("%q: %v", code, err)
		}
	}
	if _, err := DecodePairCode("  " + a.PairInfo().PairCode + "\n"); err != nil {
		t.Errorf("surrounding spaces: %v", err)
	}
}

func TestPacketFormatMatchesSerde(t *testing.T) {
	peer := Peer{Name: "PC", EndpointID: "id", Ticket: "t"}
	for want, packet := range map[string]func() (Packet, error){
		`{"PairRequest":{"token":"k","requester":{"name":"PC","endpoint_id":"id","ticket":"t"}}}`: func() (Packet, error) { return newPacket("PairRequest", pairRequest{"k", peer}) },
		`{"PairDecision":{"accepted":false,"responder":null}}`:                                    func() (Packet, error) { return newPacket("PairDecision", pairDecision{}) },
		`"Done"`: func() (Packet, error) { return newPacket("Done", nil) },
	} {
		value, err := packet()
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(value); string(got) != want {
			t.Errorf("got %s want %s", got, want)
		}
		var back Packet
		if err := json.Unmarshal([]byte(want), &back); err != nil || back.Kind != value.Kind || string(back.Body) != string(value.Body) {
			t.Errorf("%s decoded as %+v (%v)", want, back, err)
		}
	}
	for _, bad := range []string{`{}`, `{"A":1,"B":2}`, `[]`, `1`, `""`} {
		if json.Unmarshal([]byte(bad), new(Packet)) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestAuthenticatedNames(t *testing.T) {
	a := newDevice(t, "A")
	peer := a.invite(t).Peer
	peer.Name = " \x00" + strings.Repeat("é", 100)
	if got, ok := authenticated(peer.EndpointID, peer); !ok || got.Name != strings.Repeat("é", 64) {
		t.Fatalf("%q", got.Name)
	}
	peer.Name = "\n\t"
	if got, _ := authenticated(peer.EndpointID, peer); got.Name != peer.EndpointID[:10] {
		t.Fatalf("%q", got.Name)
	}
}

func TestLocalCandidates(t *testing.T) {
	var addrs []net.Addr
	for _, cidr := range []string{"127.0.0.1/8", "169.254.1.2/16", "192.168.0.7/24", "::1/128", "fe80::1/64", "2001:db8::7/64"} {
		ip, network, _ := net.ParseCIDR(cidr)
		addrs = append(addrs, &net.IPNet{IP: ip, Mask: network.Mask})
	}
	got := localCandidates(addrs, 9)
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
}
