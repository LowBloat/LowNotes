package p2p

import (
	"context"
	"encoding/base64"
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
// A device that was away may have edited the same note, so nothing live is sent
// or accepted before a synchronization with it since it was last lost: that one
// decides what becomes of concurrent texts.

const (
	liveIdleTimeout  = 60 * time.Second
	liveSendTimeout  = 30 * time.Second
	maxPresenceBytes = 64 << 10
)

// liveRetry is how long an edit waits to look again for a device that is away.
// Tests shorten it.
var liveRetry = 20 * time.Second

// liveConfirm is how long a message may stay unconfirmed before the connection
// is taken for dead, as when the other computer went to sleep.
var liveConfirm = 8 * time.Second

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

// noteEdit has the whole state of a note, so that only the newest matters.
type noteEdit struct {
	EntryID  string `json:"entry_id"`
	NotePath string `json:"note_path"`
	Update   string `json:"update_base64"`
}

// link is what this device knows about a peer and still has to tell it.
// Guarded by Service.mu.
type link struct {
	dirty    map[string]bool   // edited notes; the text is read when sent
	presence map[string][]byte // newest cursor per note

	synced    bool      // since the peer was last lost
	requested bool      // synchronize now
	due       time.Time // the next periodic synchronization
	tried     time.Time // the last one
	failures  int       // in a row
	quiet     int       // successful ones in a row that changed nothing

	repeated int // rounds in a row that asked for another

	redial bool               // the open connection may be dead
	abort  context.CancelFunc // ends the dial in progress, if any

	wake chan struct{}
	ctx  context.Context
	stop context.CancelFunc
}

func (l *link) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *link) request() {
	l.requested = true
	l.signal()
}

// lost makes the next contact start with a synchronization.
func (l *link) lost() {
	l.synced = false
	clear(l.presence) // cursors are worthless later
	l.request()
}

// startLinksLocked starts what keeps each paired device up to date.
func (s *Service) startLinksLocked() {
	if s.transport == nil || s.ctx.Err() != nil {
		return
	}
	for _, peer := range s.peers {
		id := peer.EndpointID
		if s.links[id] != nil {
			continue
		}
		ctx, stop := context.WithCancel(s.ctx)
		l := &link{
			dirty: map[string]bool{}, presence: map[string][]byte{}, requested: true,
			wake: make(chan struct{}, 1), ctx: ctx, stop: stop,
		}
		s.links[id] = l
		s.running.Go(func() { s.serveLink(id, l) })
	}
}

// BroadcastNote sends a note's new text to every paired device.
func (s *Service) BroadcastNote(path string) {
	s.eachLink(func(l *link) {
		l.dirty[path] = true
		l.quiet = 0
		next := time.Now().Add(syncInterval)
		if !l.synced {
			next = l.tried.Add(liveRetry)
		}
		if next.Before(l.due) {
			l.due = next
		}
	})
}

// BroadcastPresence sends this device's cursor in a note.
func (s *Service) BroadcastPresence(path string, update []byte) {
	if len(update) <= maxPresenceBytes {
		s.eachLink(func(l *link) {
			if l.synced {
				l.presence[path] = update
			}
		})
	}
}

// SyncNow synchronizes with every paired device, even one that was away.
func (s *Service) SyncNow() { s.eachLink((*link).request) }

// reconnect starts over with every device, however long it was away: what
// failed on the previous network says nothing about this one.
func (s *Service) reconnect() {
	s.eachLink(func(l *link) {
		l.failures, l.redial = 0, true
		l.lost()
		if l.abort != nil {
			l.abort()
		}
	})
}

func (s *Service) eachLink(change func(l *link)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.links {
		change(l)
		l.signal()
	}
}

// withLink changes what is known about one peer, if it is still paired.
func (s *Service) withLink(id string, change func(l *link)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.links[id]; l != nil {
		change(l)
	}
}

// serveLink synchronizes with one peer when due and sends it live changes in
// between, until the peer is removed or the service stops.
func (s *Service) serveLink(id string, l *link) {
	conn := &liveConn{}
	defer func() { conn.drop("live done") }()
	lastSent := time.Now()
	for l.ctx.Err() == nil {
		s.mu.Lock()
		wait := time.Until(l.due)
		syncing := l.requested || wait <= 0
		redial := l.redial
		l.redial = false
		s.mu.Unlock()
		if redial {
			conn.drop("network changed")
		}
		if syncing {
			s.syncWith(id, l)
			continue
		}
		var sent bool
		err := safely(func() (err error) {
			sent, err = s.sendNext(id, l, conn)
			return err
		})
		if err != nil && l.ctx.Err() == nil {
			slog.Debug("p2p: live message not delivered", "error", err)
			conn.drop("live")
			s.withLink(id, (*link).lost)
			continue
		}
		if sent {
			lastSent = time.Now()
			continue
		}
		if conn.Conn != nil {
			if idle := time.Until(lastSent.Add(liveIdleTimeout)); idle <= 0 {
				conn.drop("live done")
			} else {
				wait = min(wait, idle)
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-l.ctx.Done():
		case <-l.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// sendNext sends one thing. Text goes before the cursors that point into it.
func (s *Service) sendNext(id string, l *link, conn *liveConn) (bool, error) {
	s.mu.Lock()
	var note, cursor string
	var update []byte
	if l.synced {
		for note = range l.dirty {
			delete(l.dirty, note)
			break
		}
		if note == "" {
			for cursor, update = range l.presence {
				delete(l.presence, cursor)
				break
			}
		}
	}
	s.mu.Unlock()
	switch {
	case note != "":
		entry, state, err := s.options.Vault.State(note)
		if err != nil {
			if errors.Is(err, ErrNeedsSync) {
				s.withLink(id, (*link).request)
			}
			return true, nil // deleted or renamed meanwhile
		}
		err = s.sendLive(l, conn, id, note, "IdentifiedCrdt", noteEdit{entry, note, base64.StdEncoding.EncodeToString(state)})
		if errors.Is(err, errSendTooLarge) {
			slog.Warn("p2p: a note is too large to send", "note", note)
			err = nil
		}
		return true, err
	case cursor != "":
		return true, s.sendLive(l, conn, id, "", "Awareness", livePacket{cursor, update})
	}
	return false, nil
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
	s.withLink(id, func(l *link) { l.abort = cancel })
	conn, err := transport.Dial(dialCtx, ticket, alpnSync)
	s.withLink(id, func(l *link) { l.abort = nil })
	if err != nil {
		return nil, fmt.Errorf("the device did not answer: %w", err)
	}
	if conn.RemoteID() != id {
		conn.Close(1, "identity")
		return nil, Error("errors.unauthorizedDevice")
	}
	release := context.AfterFunc(ctx, func() { conn.Close(0, "closing") })
	return &dialedConn{conn, release}, nil
}

// dialedConn ends with the context it was dialed in, unblocking its streams.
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

// sendLive uses the open connection, or a new one when it has ended.
func (s *Service) sendLive(l *link, conn *liveConn, id, note, kind string, body any) error {
	var err error
	for range 2 {
		if conn.Conn == nil || isDone(conn.Conn) {
			conn.drop("done")
			if conn.Conn, err = s.dialPeer(l.ctx, id); err != nil {
				conn.Conn = nil
				return err
			}
		}
		if err = s.sendOne(l, conn, id, note, kind, body); err == nil || errors.Is(err, errSendTooLarge) {
			return err
		}
		conn.drop("live")
	}
	return err
}

func (s *Service) sendOne(l *link, conn *liveConn, id, note, kind string, body any) error {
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
	if first || note == "" {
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
		s.withLink(id, func(l *link) {
			l.dirty[note] = true
			l.lost()
		})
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
	switch packet.Kind {
	case "IdentifiedCrdt":
		var edit noteEdit
		if err := unmarshal(packet, &edit); err != nil {
			return err
		}
		update, err := base64.StdEncoding.DecodeString(edit.Update)
		if err != nil {
			return err
		}
		if err = ErrNeedsSync; s.inContact(id) {
			err = s.options.Vault.Merge(edit.EntryID, edit.NotePath, update)
		}
		if err != nil {
			s.withLink(id, (*link).request)
		}
		return err
	case "Awareness":
		var live livePacket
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
