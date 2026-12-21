package p2p

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"time"
)

// Live editing: every change to a note reaches the paired devices at once, on
// one connection per device and one stream per message.
//
// A device never merges, nor sends, a note unless both sides are known to share
// its history: merging two unrelated notes that happen to have the same name
// would put both texts in one file. A received update proves it; so does the
// file list a v0.5 device sends when it tries to synchronize, and between v6
// devices a direct question does.

const (
	liveIdleTimeout = 60 * time.Second
	liveSendTimeout = 30 * time.Second
	// How long a different note of the same name is left alone.
	unrelatedRetry   = 10 * time.Minute
	maxPresenceBytes = 64 << 10
)

// liveRetry is how often to ask again about a note not known to share its
// history, and to send again what did not arrive. Tests shorten it.
var liveRetry = 20 * time.Second

// liveConfirm is how long a message may stay unconfirmed before the connection
// is taken for dead, as when the other computer went to sleep.
var liveConfirm = 8 * time.Second

// ErrUnrelated refuses an update for a note that is not the same note here.
const ErrUnrelated = Error("live update for an unrelated note")

var errAway = errors.New("the device did not answer")

// Notes is the vault of a Service. Paths come from other devices: every method
// refuses one that does not name an existing note exactly.
type Notes interface {
	// Merge applies a peer's full state, or returns ErrUnrelated.
	Merge(path string, state []byte) error
	// State is the note's current full state.
	State(path string) ([]byte, error)
	// StateFile is the note's history as stored in the vault, and its name there.
	StateFile(path string) (name string, data []byte, err error)
	// SharesHistory compares a note with a history file of another device.
	SharesHistory(path string, file []byte) (bool, error)
	// StateHashes has the stored history files, by note.
	StateHashes() map[string]StateHash
}

type StateHash struct{ Name, Hash string }

// Numbers is a byte array in the form Rust gives Vec<u8>: a list of numbers.
type Numbers []byte

func (n Numbers) MarshalJSON() ([]byte, error) {
	out := make([]byte, 0, len(n)*4+2)
	out = append(out, '[')
	for i, b := range n {
		if i > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendUint(out, uint64(b), 10)
	}
	return append(out, ']'), nil
}

// UnmarshalJSON receives syntactically valid JSON from the decoder.
func (n *Numbers) UnmarshalJSON(data []byte) error {
	if len(data) < 2 || data[0] != '[' {
		return errors.New("expected a list of bytes")
	}
	out := make([]byte, 0, len(data)/3)
	value := -1
	for _, c := range data[1:] {
		switch {
		case c >= '0' && c <= '9':
			value = max(value, 0)*10 + int(c-'0')
			if value > 255 {
				return errors.New("a byte is over 255")
			}
		case c == ',' || c == ']':
			if value >= 0 {
				out = append(out, byte(value))
			}
			value = -1
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
		default:
			return errors.New("expected a list of bytes")
		}
	}
	*n = out
	return nil
}

type livePacket struct {
	NotePath string  `json:"note_path"`
	Update   Numbers `json:"update"`
}

type fileMeta struct {
	Path     string `json:"path"`
	Modified uint64 `json:"modified_ms"`
	Size     uint64 `json:"size"`
	Hash     string `json:"hash"`
}

type fileRequest struct {
	Path string `json:"path"`
}

type filePut struct {
	Meta    fileMeta `json:"meta"`
	Content Numbers  `json:"content"`
}

// link is what this device knows about a peer and still has to tell it.
// Guarded by Service.mu.
type link struct {
	dirty    map[string]bool      // edited notes; the text is read when sent
	presence map[string][]byte    // newest cursor per note
	askAt    map[string]time.Time // notes in use here, and when to ask about each
	shared   map[string]bool      // notes known to have the same history there
	wake     chan struct{}
	ctx      context.Context
	stop     context.CancelFunc
}

func (l *link) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// linkLocked returns the link of a paired device, starting its sender.
func (s *Service) linkLocked(id string) *link {
	if l := s.links[id]; l != nil {
		return l
	}
	ctx, stop := context.WithCancel(s.ctx)
	l := &link{
		dirty: map[string]bool{}, presence: map[string][]byte{},
		askAt: map[string]time.Time{}, shared: map[string]bool{},
		wake: make(chan struct{}, 1), ctx: ctx, stop: stop,
	}
	s.links[id] = l
	s.running.Go(func() { s.deliver(id, l) })
	return l
}

// BroadcastNote sends a note's new text to every paired device that has it.
func (s *Service) BroadcastNote(path string) {
	s.broadcast(path, func(l *link) { l.dirty[path] = true })
}

// BroadcastPresence sends this device's cursor in a note.
func (s *Service) BroadcastPresence(path string, update []byte) {
	if len(update) > maxPresenceBytes {
		return
	}
	s.broadcast(path, func(l *link) { l.presence[path] = update })
}

func (s *Service) broadcast(path string, add func(l *link)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transport == nil || s.ctx.Err() != nil {
		return
	}
	for _, peer := range s.peers {
		l := s.linkLocked(peer.EndpointID)
		add(l)
		if _, ok := l.askAt[path]; !ok {
			l.askAt[path] = time.Time{}
		}
		l.signal()
	}
}

// setShared records whether a peer's note is the same note as here.
func (s *Service) setShared(id, path string, shared bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isPeerLocked(id) || s.ctx.Err() != nil {
		return
	}
	l := s.linkLocked(id)
	if shared {
		l.shared[path] = true
		l.signal()
	} else {
		delete(l.shared, path)
		delete(l.dirty, path)
		l.askAt[path] = time.Now().Add(unrelatedRetry)
	}
}

type task int

const (
	taskNone task = iota
	taskNote
	taskAsk
	taskPresence
)

// nextTask takes one thing to send. Text goes before the cursors that point
// into it.
func (s *Service) nextTask(l *link) (task, string, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for path := range l.dirty {
		if l.shared[path] {
			delete(l.dirty, path)
			return taskNote, path, nil
		}
	}
	for path, at := range l.askAt {
		if !l.shared[path] && time.Now().After(at) {
			l.askAt[path] = time.Now().Add(liveRetry)
			return taskAsk, path, nil
		}
	}
	for path, update := range l.presence {
		delete(l.presence, path)
		return taskPresence, path, update
	}
	return taskNone, "", nil
}

// deliver sends to one peer until it is removed or the service stops.
func (s *Service) deliver(id string, l *link) {
	conn := &liveConn{}
	defer conn.drop("live done")
	retry := time.NewTicker(liveRetry)
	defer retry.Stop()
	lastSent := time.Now()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-l.wake:
		case <-retry.C:
			if time.Since(lastSent) > liveIdleTimeout {
				conn.drop("live done")
			}
			s.mu.Lock()
			waiting := len(l.dirty) > 0
			s.mu.Unlock()
			if !waiting {
				continue
			}
		}
	drain:
		for l.ctx.Err() == nil {
			kind, path, update := s.nextTask(l)
			var err error
			switch kind {
			case taskNone:
				break drain
			case taskNote:
				var state []byte
				if state, err = s.options.Notes.State(path); err != nil {
					continue // deleted or renamed meanwhile
				}
				if err = s.sendLive(l, conn, id, "CrdtUpdate", livePacket{path, state}); err != nil && !errors.Is(err, errSendTooLarge) {
					s.mu.Lock()
					l.dirty[path] = true
					s.mu.Unlock()
				}
			case taskAsk:
				var shared bool
				if shared, err = s.askShared(l, id, path); err == nil {
					s.setShared(id, path, shared)
				}
			case taskPresence:
				err = s.sendLive(l, conn, id, "Awareness", livePacket{path, update})
			}
			if err != nil {
				slog.Debug("p2p: live message not delivered", "error", err)
				if errors.Is(err, errAway) {
					s.mu.Lock()
					clear(l.presence) // cursors are worthless later
					s.mu.Unlock()
					break drain // until the next change or retry
				}
				if kind == taskNote {
					break drain
				}
				continue
			}
			lastSent = time.Now()
		}
	}
}

func (s *Service) dialPeer(ctx context.Context, id string) (Conn, error) {
	s.mu.Lock()
	transport, ticket := s.transport, ""
	for _, peer := range s.peers {
		if peer.EndpointID == id {
			ticket = peer.Ticket
		}
	}
	s.mu.Unlock()
	if ticket == "" {
		return nil, Error("errors.unauthorizedDevice")
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := transport.Dial(dialCtx, ticket, alpnPair)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAway, err)
	}
	if conn.RemoteID() != id {
		conn.Close(1, "identity")
		return nil, Error("errors.unauthorizedDevice")
	}
	release := context.AfterFunc(ctx, func() { conn.Close(0, "closing") })
	return &dialedConn{conn, release}, nil
}

// dialedConn ends with the context it was dialed in, unblocking its writes.
type dialedConn struct {
	Conn
	release func() bool
}

func (c *dialedConn) Close(code uint64, reason string) {
	c.release()
	c.Conn.Close(code, reason)
}

// liveConn is the connection a sender reuses.
type liveConn struct {
	Conn
	confirms bool // a message was sent before, so the next ones are confirmed
}

func (c *liveConn) drop(reason string) {
	if c.Conn != nil {
		c.Conn.Close(0, reason)
		c.Conn, c.confirms = nil, false
	}
}

// sendLive uses the open connection, or a new one when it has ended: older
// versions close it after each message.
func (s *Service) sendLive(l *link, conn *liveConn, id, kind string, body livePacket) error {
	var err error
	for range 2 {
		if conn.Conn == nil || isDone(conn.Conn) {
			conn.drop("done")
			if conn.Conn, err = s.dialPeer(l.ctx, id); err != nil {
				conn.Conn = nil
				return err
			}
		}
		if err = s.sendOne(l, conn, kind, body); err == nil || errors.Is(err, errSendTooLarge) {
			return err
		}
		conn.drop("live")
	}
	return err
}

func (s *Service) sendOne(l *link, conn *liveConn, kind string, body livePacket) error {
	ctx, cancel := context.WithTimeout(l.ctx, liveSendTimeout)
	defer cancel()
	stream, err := conn.OpenStream(ctx)
	if err != nil {
		return err
	}
	_ = stream.SetWriteDeadline(time.Now().Add(liveSendTimeout))
	if err := sendPacket(stream, kind, body); err != nil {
		stream.CancelRead(0)
		return err
	}
	if err := stream.CloseWrite(); err != nil {
		return err
	}
	// The receiver ends its half of the stream once the message is handled,
	// except for the first of a connection, where v0.5 never does.
	first := !conn.confirms
	conn.confirms = true
	if first || kind != "CrdtUpdate" {
		stream.CancelRead(0) // both halves must end for the stream to be freed
		return nil
	}
	open := conn.Conn
	go func() {
		_ = stream.SetReadDeadline(time.Now().Add(liveConfirm))
		_, err := stream.Read(make([]byte, 1))
		stream.CancelRead(0)
		if errors.Is(err, io.EOF) {
			return
		}
		open.Close(1, "unconfirmed")
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.ctx.Err() == nil {
			l.dirty[body.NotePath] = true
			l.signal()
		}
	}()
	return nil
}

func isDone(conn Conn) bool {
	select {
	case <-conn.Done():
		return true
	default:
		return false
	}
}

// askShared asks a v6 device for its history of a note. A v0.5 device ends the
// connection instead of answering, but it also takes it as a sign that this
// device is back and soon sends its file list (see checkManifest).
func (s *Service) askShared(l *link, id, path string) (bool, error) {
	conn, err := s.dialPeer(l.ctx, id)
	if err != nil {
		return false, err
	}
	defer conn.Close(0, "answered")
	ctx, cancel := context.WithTimeout(l.ctx, liveSendTimeout)
	defer cancel()
	stream, err := conn.OpenStream(ctx)
	if err != nil {
		return false, err
	}
	file, err := requestFile(stream, path, liveSendTimeout)
	if err != nil {
		return false, err
	}
	return s.options.Notes.SharesHistory(path, file)
}

func requestFile(stream Stream, path string, timeout time.Duration) ([]byte, error) {
	_ = stream.SetWriteDeadline(time.Now().Add(timeout))
	if err := sendPacket(stream, "Request", fileRequest{path}); err != nil {
		return nil, err
	}
	packet, err := recvPacket(stream, maxPacketBytes, timeout)
	if err != nil {
		return nil, err
	}
	var put filePut
	if packet.Kind != "Put" {
		return nil, errors.New("no history for this note: " + packet.Kind)
	}
	if err := unmarshal(packet, &put); err != nil {
		return nil, err
	}
	return put.Content, nil
}

// answerState is the other side of askShared.
func (s *Service) answerState(conn Conn, stream Stream, packet Packet) error {
	var request fileRequest
	if err := unmarshal(packet, &request); err != nil {
		conn.Close(1, "request")
		return err
	}
	_ = stream.SetWriteDeadline(time.Now().Add(liveSendTimeout))
	name, data, err := s.options.Notes.StateFile(request.Path)
	if err != nil {
		err = sendPacket(stream, "Done", nil)
	} else {
		err = sendPacket(stream, "Put", filePut{Meta: fileMeta{Path: name, Size: uint64(len(data))}, Content: data})
	}
	if err != nil {
		conn.Close(1, "answer")
		return err
	}
	_ = stream.CloseWrite()
	s.linger(conn)
	conn.Close(0, "answered")
	return nil
}

// checkManifest learns from the file list of a v0.5 device which notes are the
// same on both sides. Reading its history changes nothing there.
func (s *Service) checkManifest(conn Conn, stream Stream, packet Packet) error {
	var manifest map[string]fileMeta
	if err := unmarshal(packet, &manifest); err != nil {
		conn.Close(1, "manifest")
		return err
	}
	id := conn.RemoteID()
	hashes := s.options.Notes.StateHashes()
	s.mu.Lock()
	if !s.isPeerLocked(id) || s.ctx.Err() != nil {
		s.mu.Unlock()
		conn.Close(1, "unauthorized")
		return Error("errors.unauthorizedDevice")
	}
	l := s.linkLocked(id)
	previous := l.shared
	l.shared = map[string]bool{}
	var unknown []string
	for path, state := range hashes {
		meta, listed := manifest[state.Name]
		if !listed {
			continue // deleted there, or never created
		}
		if meta.Hash == state.Hash || previous[path] {
			l.shared[path] = true
		} else if _, inUse := l.askAt[path]; inUse {
			unknown = append(unknown, path)
		}
	}
	l.signal()
	s.mu.Unlock()
	for _, path := range unknown {
		file, err := requestFile(stream, hashes[path].Name, liveSendTimeout)
		if err != nil {
			conn.Close(1, "history")
			return err
		}
		if shared, err := s.options.Notes.SharesHistory(path, file); err == nil {
			s.setShared(id, path, shared)
		}
	}
	// Not "Done": nothing was synchronized, and the other device must not say so.
	conn.Close(1, "unsupported")
	return nil
}

// receiveLive handles the first live message and the ones that follow it on
// new streams, in order, until the peer goes quiet.
func (s *Service) receiveLive(conn Conn, stream Stream, packet Packet) error {
	id := conn.RemoteID()
	for {
		if !s.isPeer(id) { // removed while connected
			conn.Close(1, "unauthorized")
			return Error("errors.unauthorizedDevice")
		}
		if err := s.applyLive(id, packet); err != nil {
			slog.Debug("p2p: live update not applied", "error", err)
		}
		// Both halves must end for the stream to be freed.
		_ = stream.CloseWrite()
		_ = stream.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = stream.Read(make([]byte, 1))
		stream.CancelRead(0)

		ctx, cancel := context.WithTimeout(s.ctx, liveIdleTimeout)
		next, err := conn.AcceptStream(ctx)
		cancel()
		if err != nil {
			conn.Close(0, "idle")
			return nil
		}
		stream = next
		if packet, err = recvPacket(stream, maxPacketBytes, packetReadTimeout); err != nil {
			conn.Close(1, "packet")
			return err
		}
	}
}

func (s *Service) applyLive(id string, packet Packet) error {
	var live livePacket
	switch packet.Kind {
	case "CrdtUpdate":
		if err := unmarshal(packet, &live); err != nil {
			return err
		}
		err := s.options.Notes.Merge(live.NotePath, live.Update)
		if err == nil || errors.Is(err, ErrUnrelated) {
			s.setShared(id, live.NotePath, err == nil)
		}
		return err
	case "Awareness":
		if err := unmarshal(packet, &live); err != nil {
			return err
		}
		if len(live.Update) > maxPresenceBytes {
			return ErrPacketTooLarge
		}
		s.emit("p2p:awareness", Event{Type: "RemoteAwareness", NotePath: live.NotePath, Update: live.Update})
		return nil
	}
	return errors.New("not a live message: " + packet.Kind)
}
