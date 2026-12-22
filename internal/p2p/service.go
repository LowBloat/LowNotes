package p2p

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"lownotes/internal/diagnostics"
)

const (
	// alpnPair is the protocol every LowNotes version pairs with.
	alpnPair = "lownotes/sync/2"
	// alpnSync is the only one spoken for the rest. LowNotes has it since 0.3.4.
	alpnSync = "lownotes/sync/5"

	pairAnswerTimeout = 120 * time.Second

	// How long the side that answered waits for its answer to arrive.
	lingerTimeout = 5 * time.Second
	// Unknown devices share this many connections.
	maxPendingUnauthenticated = 16
)

// dialTimeout covers a slow relay. Tests shorten it.
var dialTimeout = 30 * time.Second

// Identity is what this device shows to others for one vault.
type Identity struct {
	DeviceName string
	SecretKey  [32]byte
	VaultID    string
	VaultName  string
}

// Store keeps pairing results in the settings.
type Store interface {
	SavePeer(vaultID string, peer Peer) error
	// RotateToken replaces the pairing token and returns the saved one.
	RotateToken(vaultID string) (string, error)
}

// BindFunc opens the endpoint of an identity; BindIroh is the real one.
type BindFunc func(ctx context.Context, secret [32]byte, alpns ...string) (Transport, error)

type Options struct {
	Identity Identity
	Token    string
	Peers    []Peer
	Store    Store
	Vault    Vault
	// Emit sends an interface event.
	Emit func(name string, payload any)
	Bind BindFunc
}

type PairInfo struct {
	PairCode   string `json:"pair_code"`
	EndpointID string `json:"endpoint_id"`
}

// Event is the payload of every p2p:* interface event.
type Event struct {
	Type       string  `json:"type"`
	PairCode   string  `json:"pair_code,omitempty"`
	EndpointID string  `json:"endpoint_id,omitempty"`
	RequestID  string  `json:"request_id,omitempty"`
	Peer       any     `json:"peer,omitempty"`
	Message    string  `json:"message,omitempty"`
	NotePath   string  `json:"note_path,omitempty"`
	Update     Numbers `json:"update,omitempty"`
	Changed    *int    `json:"changed,omitempty"`
	// ConflictPath is the copy that keeps a text which lost its place.
	ConflictPath string `json:"conflict_path,omitempty"`
}

// Service is the network of the active vault, from Start to Stop.
type Service struct {
	options Options
	ctx     context.Context
	cancel  context.CancelFunc
	running sync.WaitGroup
	slots   chan struct{}

	mu        sync.Mutex
	transport Transport // nil until bound
	token     string
	peers     []Peer
	info      *PairInfo
	answers   map[string]chan bool // by requesting endpoint
	dialing   map[string]bool
	links     map[string]*link // by peer
}

// Start returns at once; the endpoint binds in the background.
func Start(options Options) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		options: options, ctx: ctx, cancel: cancel,
		slots: make(chan struct{}, maxPendingUnauthenticated),
		token: options.Token, peers: slices.Clone(options.Peers),
		answers: map[string]chan bool{}, dialing: map[string]bool{},
		links: map[string]*link{},
	}
	s.running.Add(1)
	go s.run()
	return s
}

func (s *Service) run() {
	defer s.running.Done()
	transport, err := s.options.Bind(s.ctx, s.options.Identity.SecretKey, alpnPair, alpnSync)
	if err != nil {
		if s.ctx.Err() == nil {
			slog.Error("p2p: network unavailable", "error", err)
			s.emitError("", ErrUnavailable)
		}
		return
	}
	defer transport.Close()
	s.mu.Lock()
	s.transport = transport
	s.startLinksLocked()
	s.mu.Unlock()
	s.publishPairCode()
	s.running.Go(func() { transport.WatchTicket(s.ctx, s.publishPairCode) })
	s.running.Go(func() { transport.WatchNetwork(s.ctx, s.reconnect) })

	var connections sync.WaitGroup
	defer connections.Wait() // before the transport closes
	for {
		attempt, err := transport.Accept(s.ctx)
		if s.ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Error("p2p: stopped accepting connections", "error", err)
			s.emitError("", ErrUnavailable)
			<-s.ctx.Done()
			return
		}
		connections.Go(func() {
			if err := safely(func() error { return s.serve(attempt) }); err != nil && s.ctx.Err() == nil {
				slog.Debug("p2p: incoming connection ended", "error", err)
			}
		})
	}
}

// Stop closes the endpoint, so another service can use the same identity.
func (s *Service) Stop() {
	s.mu.Lock() // nothing new starts once this is released
	s.cancel()
	s.mu.Unlock()
	s.running.Wait()
}

func (s *Service) VaultID() string { return s.options.Identity.VaultID }

func (s *Service) PairInfo() *PairInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.info
}

func (s *Service) SetPeers(peers []Peer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peers = slices.Clone(peers)
	for id, l := range s.links {
		if !s.isPeerLocked(id) {
			l.stop()
			delete(s.links, id)
		}
	}
	s.startLinksLocked()
}

// SetToken publishes a new pair code; codes with the old token stop working.
func (s *Service) SetToken(token string) {
	s.mu.Lock()
	s.token = token
	s.mu.Unlock()
	s.publishPairCode()
}

// AnswerPair settles a request announced by a PairRequested event.
func (s *Service) AnswerPair(requestID string, accept bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if answer, ok := s.answers[requestID]; ok {
		delete(s.answers, requestID)
		answer <- accept
	}
}

// RequestPair dials the device that shared the invite. The outcome arrives as
// a PairApproved or Error event.
func (s *Service) RequestPair(invite Invite) error {
	target := invite.Peer.EndpointID
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transport == nil || s.ctx.Err() != nil {
		return ErrUnavailable
	}
	if target == s.transport.ID() {
		return ErrInvalidPairCode
	}
	if s.dialing[target] {
		return nil
	}
	s.dialing[target] = true
	transport := s.transport
	s.running.Go(func() {
		err := s.dialPair(transport, invite)
		s.mu.Lock()
		delete(s.dialing, target)
		s.mu.Unlock()
		if err != nil && s.ctx.Err() == nil {
			slog.Warn("p2p: pairing failed", "error", err)
			message := ErrPairFailed
			for _, known := range []Error{ErrPairRejected, ErrPairTimeout, ErrInvalidResponse} {
				if errors.Is(err, known) {
					message = known
				}
			}
			s.emitError(target, message)
		}
	})
	return nil
}

func (s *Service) dialPair(transport Transport, invite Invite) error {
	dialCtx, cancel := context.WithTimeout(s.ctx, dialTimeout)
	defer cancel()
	conn, err := transport.Dial(dialCtx, invite.Peer.Ticket, alpnPair)
	if err != nil {
		return err
	}
	defer s.closeOnStop(conn)()
	stream, err := conn.OpenStream(dialCtx)
	if err != nil {
		conn.Close(1, "stream")
		return err
	}
	request := pairRequest{Token: invite.Token, Requester: s.self(transport)}
	_ = stream.SetWriteDeadline(time.Now().Add(firstPacketTimeout))
	if err := sendPacket(stream, "PairRequest", request); err != nil {
		conn.Close(1, "request")
		return err
	}
	packet, err := recvPacket(stream, maxUnauthenticatedPacketBytes, pairAnswerTimeout)
	if err != nil {
		conn.Close(1, "response")
		if isTimeout(err) {
			return ErrPairTimeout
		}
		return err
	}
	var decision pairDecision
	if packet.Kind != "PairDecision" || unmarshal(packet, &decision) != nil {
		conn.Close(1, "response")
		return ErrInvalidResponse
	}
	if !decision.Accepted {
		conn.Close(0, "rejected")
		return ErrPairRejected
	}
	// The responder's own ticket is fresher than the one in the code.
	claimed := invite.Peer
	if decision.Responder != nil {
		claimed = *decision.Responder
	}
	peer, ok := authenticated(conn.RemoteID(), claimed)
	if !ok {
		conn.Close(1, "identity")
		return ErrInvalidResponse
	}
	conn.Close(0, "paired")
	s.addPeer(peer)
	return nil
}

// safely turns a panic into an error: nothing a device sends may end the app.
func safely(run func() error) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			slog.Error("p2p: internal error", "panic", diagnostics.Cause(cause), "stack", string(debug.Stack()))
			err = errors.New("internal error")
		}
	}()
	return run()
}

func (s *Service) serve(attempt Attempt) error {
	handshake, cancel := context.WithTimeout(s.ctx, firstPacketTimeout)
	defer cancel()
	conn, err := attempt.Handshake(handshake)
	if err != nil {
		return err
	}
	defer s.closeOnStop(conn)()
	known := s.isPeer(conn.RemoteID())
	limit := maxPacketBytes
	if !known {
		limit = maxUnauthenticatedPacketBytes
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			conn.Close(1, "busy")
			return errors.New("too many unknown devices")
		}
	}
	stream, err := conn.AcceptStream(handshake)
	if err != nil {
		conn.Close(1, "no stream")
		return err
	}
	packet, err := recvPacket(stream, limit, firstPacketTimeout)
	if err != nil {
		conn.Close(1, "packet")
		return err
	}
	if !known && packet.Kind != "PairRequest" {
		conn.Close(1, "unauthorized")
		return Error("errors.unauthorizedDevice")
	}
	switch packet.Kind {
	case "PairRequest":
		return s.answerPair(conn, stream, packet, known)
	case "IdentifiedCrdt", "Awareness":
		return s.receiveLive(conn, stream, packet)
	case "Catalog":
		return s.serveSync(conn, stream, packet)
	}
	conn.Close(1, "unsupported")
	return errors.New("unsupported packet: " + packet.Kind)
}

func (s *Service) answerPair(conn Conn, stream Stream, packet Packet, known bool) error {
	remoteID := conn.RemoteID()
	var request pairRequest
	if err := unmarshal(packet, &request); err != nil {
		conn.Close(1, "request")
		return err
	}
	requester, valid := authenticated(remoteID, request.Requester)
	accepted := known
	if !known && valid && tokensMatch(request.Token, s.currentToken()) {
		accepted = s.ask(conn, requester)
	}
	// The token is spent once: a second request that was waiting on the same
	// code loses to the first one approved.
	if accepted && !known && !tokensMatch(request.Token, s.currentToken()) {
		accepted = false
	}
	decision := pairDecision{Accepted: accepted}
	if accepted {
		s.mu.Lock()
		transport := s.transport
		s.mu.Unlock()
		self := s.self(transport)
		decision.Responder = &self
	}
	_ = stream.SetWriteDeadline(time.Now().Add(firstPacketTimeout))
	if err := sendPacket(stream, "PairDecision", decision); err != nil {
		conn.Close(1, "decision")
		return err
	}
	_ = stream.CloseWrite()
	if accepted && valid {
		// Before waiting: the new peer starts synchronizing right away.
		s.addPeer(requester)
		if !known {
			s.rotateToken()
		}
	}
	s.linger(conn)
	conn.Close(0, "pair complete")
	return nil
}

// linger waits for the peer to close: closing first drops what is in flight.
func (s *Service) linger(conn Conn) {
	select {
	case <-conn.Done():
	case <-time.After(lingerTimeout):
	case <-s.ctx.Done():
	}
}

// ask shows the request to the user and waits for the answer.
func (s *Service) ask(conn Conn, requester Peer) bool {
	id := requester.EndpointID
	answer := make(chan bool, 1)
	s.mu.Lock()
	if previous, ok := s.answers[id]; ok {
		previous <- false
	}
	s.answers[id] = answer
	s.mu.Unlock()
	s.emit("p2p:pair-requested", Event{Type: "PairRequested", RequestID: id, Peer: requester})

	accepted := false
	select {
	case accepted = <-answer:
	case <-conn.Done():
	case <-time.After(pairAnswerTimeout):
	case <-s.ctx.Done():
	}
	s.mu.Lock()
	if s.answers[id] == answer {
		delete(s.answers, id)
	}
	s.mu.Unlock()
	if !accepted {
		s.emit("p2p:pair-rejected", Event{Type: "PairRejected", Peer: id})
	}
	return accepted
}

// addPeer allows a device to synchronize, or refreshes its ticket.
func (s *Service) addPeer(peer Peer) {
	s.mu.Lock()
	if i := slices.IndexFunc(s.peers, func(p Peer) bool { return p.EndpointID == peer.EndpointID }); i >= 0 {
		s.peers[i] = peer
	} else {
		s.peers = append(s.peers, peer)
	}
	s.startLinksLocked()
	s.mu.Unlock()
	if err := s.options.Store.SavePeer(s.options.Identity.VaultID, peer); err != nil {
		// It works until the app closes, then it must be paired again.
		slog.Error("p2p: could not save the paired device", "error", err)
	}
	s.emit("p2p:pair-approved", Event{Type: "PairApproved", Peer: peer})
}

// rotateToken makes a used pair code worthless to whoever else has a copy.
func (s *Service) rotateToken() {
	token, err := s.options.Store.RotateToken(s.options.Identity.VaultID)
	if err != nil {
		// Not saved, but the used code must still die for this session.
		slog.Error("p2p: could not save the new pairing token", "error", err)
		token = NewPairingToken()
	}
	s.SetToken(token)
}

func (s *Service) publishPairCode() {
	s.mu.Lock()
	if s.transport == nil {
		s.mu.Unlock()
		return
	}
	identity := s.options.Identity
	code, err := EncodePairCode(Invite{
		Peer: s.self(s.transport), Token: s.token,
		VaultID: identity.VaultID, VaultName: identity.VaultName,
	})
	if err != nil || s.info != nil && s.info.PairCode == code {
		s.mu.Unlock()
		return
	}
	info := &PairInfo{PairCode: code, EndpointID: s.transport.ID()}
	s.info = info
	s.mu.Unlock()
	s.emit("p2p:ready", Event{Type: "Ready", PairCode: info.PairCode, EndpointID: info.EndpointID})
}

func (s *Service) self(transport Transport) Peer {
	return Peer{Name: s.options.Identity.DeviceName, EndpointID: transport.ID(), Ticket: transport.Ticket()}
}

func (s *Service) isPeer(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isPeerLocked(id)
}

func (s *Service) isPeerLocked(id string) bool {
	return slices.ContainsFunc(s.peers, func(p Peer) bool { return p.EndpointID == id })
}

func (s *Service) currentToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// closeOnStop ends the connection with the service, unblocking its reads. Call
// the returned function when done with the connection.
func (s *Service) closeOnStop(conn Conn) func() {
	stop := context.AfterFunc(s.ctx, func() { conn.Close(0, "closing") })
	return func() { stop() }
}

func (s *Service) emit(name string, event Event) {
	if s.ctx.Err() == nil {
		s.options.Emit(name, event)
	}
}

func (s *Service) emitError(peer string, message Error) {
	event := Event{Type: "Error", Message: string(message)}
	if peer != "" {
		event.Peer = peer
	}
	s.emit("p2p:error", event)
}
