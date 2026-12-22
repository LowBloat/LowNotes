package p2p

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"lukechampine.com/blake3"
)

// Synchronization makes two vaults equal, as described in docs/SYNC-PROTOCOL.md
// for lownotes/sync/5. First both sides agree on the structure: which notes
// exist and where. Then the side that was dialed compares the file lists, sends
// what the other lacks and asks for what it lacks itself.

const (
	syncWriteTimeout = 180 * time.Second
	quietMax         = 10 * time.Minute
	maxRepeats       = 5
	awayMax          = 15 * time.Minute
	linksPath        = ".lownotes/links.json"
	linkSetPath      = ".lownotes/link-operations.json"
	imagesPrefix     = ".lownotes/images/"
	statesPrefix     = ".lownotes/crdt/"

	// MaxFileBytes is what fits in one packet, in base64.
	MaxFileBytes = maxPacketBytes/4*3 - 16<<10
)

// syncInterval is how often to look for differences that no message announced,
// such as files changed by another program.
var syncInterval = 60 * time.Second

// syncRetry is how long to wait after a first failure.
var syncRetry = 2 * time.Second

// ErrNeedsSync refuses a live edit of a note that is not known here yet.
const ErrNeedsSync = Error("the note needs a synchronization first")

// Vault is what a Service synchronizes. Paths, identities and contents come
// from other devices: every method checks them.
type Vault interface {
	// Catalog is the structural history, including files found just now.
	Catalog() (json.RawMessage, error)
	// MergeCatalog applies the history of another device to the files.
	MergeCatalog(remote json.RawMessage) (merged json.RawMessage, changed int, err error)
	// Manifest lists the files. Taking in what other programs changed may have
	// made copies, like Write.
	Manifest() (files Manifest, copied bool, err error)
	// Read returns a listed file and the identity of the note it belongs to.
	Read(path string) (id string, data []byte, err error)
	// Write merges a file of another device. copied means that a text was kept
	// in a new note, which other devices do not have yet. live means that both
	// devices were in contact while they edited.
	Write(id, path string, data []byte, live bool) (changed, copied bool, err error)
	// State is the identity and the full history of the note at a path.
	State(path string) (id string, state []byte, err error)
	// Merge applies a live edit, or returns ErrNeedsSync.
	Merge(id, path string, update []byte) error
}

type FileMeta struct {
	Path     string `json:"path"`
	Modified uint64 `json:"modified_ms"`
	Size     uint64 `json:"size"`
	Hash     string `json:"hash"`
}

type Manifest map[string]FileMeta

type fileRequest struct {
	Path string `json:"path"`
}

// filePut is every packet with a file: a note or its history with an identity,
// a picture without one, or the link set as plain JSON.
type filePut struct {
	EntryID string          `json:"entry_id,omitempty"`
	Meta    FileMeta        `json:"meta"`
	Base64  *string         `json:"content_base64,omitempty"`
	JSON    json.RawMessage `json:"content,omitempty"`
}

// IsState tells whether a path is the history of a note.
func IsState(path string) bool {
	return strings.HasPrefix(path, statesPrefix) && strings.HasSuffix(path, ".bin")
}

func isLinks(path string) bool { return path == linksPath || path == linkSetPath }

func statePath(note string) string { return statesPrefix + hashOf([]byte(note)) + ".bin" }

func hashOf(data []byte) string {
	sum := blake3.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m Manifest) has(path string) bool { _, ok := m[path]; return ok }

// missing lists what "from" has to give to "to".
func missing(from, to Manifest) []string {
	var paths []string
	for _, path := range slices.Sorted(maps.Keys(from)) {
		have, theirs := from[path], to[path]
		switch {
		case path == linksPath && from.has(linkSetPath) && to.has(linkSetPath):
			continue // only a view of the set
		case !strings.HasPrefix(path, ".lownotes/") && (from.has(statePath(path)) || to.has(statePath(path))):
			continue // the text comes from the history
		case !to.has(path):
		case have.Hash == theirs.Hash:
			continue
		case !IsState(path) && !isLinks(path) && have.Modified <= theirs.Modified:
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

// syncWith dials a peer for one synchronization.
func (s *Service) syncWith(id string, l *link) {
	name := ""
	s.mu.Lock()
	l.requested, l.tried = false, time.Now()
	clear(l.dirty) // what is edited from here on may not be included
	for _, peer := range s.peers {
		if peer.EndpointID == id {
			name = peer.Name
		}
	}
	s.mu.Unlock()
	s.emit("p2p:syncing", Event{Type: "Syncing", Peer: name})
	var changed int
	var copied bool
	err := safely(func() (err error) {
		changed, copied, err = s.dialSync(l.ctx, id)
		return err
	})
	if l.ctx.Err() != nil {
		return
	}
	if err == nil {
		s.finishSync(id, name, changed, copied)
		return
	}
	slog.Warn("p2p: synchronization failed", "device", name, "error", err)
	tell := false
	s.withLink(id, func(l *link) {
		// The first time may be a file that changed on the way.
		wait := syncRetry
		if l.failures > 0 {
			wait = min(syncInterval<<min(l.failures-1, 4), awayMax)
		}
		tell = l.failures == 1
		l.due = time.Now().Add(wait)
		l.failures++
		l.synced = false
	})
	if tell {
		s.emitError(name, "errors.syncFailed")
	}
}

// inContact tells whether a peer has not been lost since a synchronization.
func (s *Service) inContact(id string) (live bool) {
	s.withLink(id, func(l *link) { live = l.synced })
	return live
}

// finishSync records a success, whoever dialed, and tells the interface.
func (s *Service) finishSync(id, name string, changed int, copied bool) {
	s.mu.Lock()
	for other, l := range s.links {
		if other != id {
			if changed > 0 {
				l.request() // they may not have it either
			}
			continue
		}
		l.synced, l.failures = true, 0
		if l.quiet++; changed > 0 {
			l.quiet = 0
		}
		l.due = time.Now().Add(min(syncInterval<<min(max(l.quiet-1, 0), 4), quietMax))
		if copied && l.repeated < maxRepeats {
			l.repeated++ // unless each round makes work for the next one
			l.requested = true
		} else {
			l.repeated = 0
		}
		l.signal()
	}
	s.mu.Unlock()
	s.emit("p2p:synced", Event{Type: "Synced", Peer: name, Changed: &changed})
}

func send(stream Stream, kind string, body any) error {
	_ = stream.SetWriteDeadline(time.Now().Add(syncWriteTimeout))
	return sendPacket(stream, kind, body)
}

func expect(stream Stream, kind string) (json.RawMessage, error) {
	packet, err := recvPacket(stream, maxPacketBytes, packetReadTimeout)
	if err == nil && packet.Kind != kind {
		err = fmt.Errorf("%w: %s instead of %s", errUnexpected, packet.Kind, kind)
	}
	return packet.Body, err
}

const errUnexpected = Error("errors.unexpectedPacketSync")

func (s *Service) dialSync(ctx context.Context, id string) (changed int, copied bool, err error) {
	conn, err := s.dialPeer(ctx, id)
	if err != nil {
		return 0, false, err
	}
	defer func() {
		if err != nil {
			conn.Close(1, "sync failed")
		} else {
			conn.Close(0, "sync done")
		}
	}()
	openCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	live := s.inContact(id)
	stream, err := conn.OpenStream(openCtx)
	if err != nil {
		return 0, false, err
	}
	catalog, err := s.options.Vault.Catalog()
	if err != nil {
		return 0, false, err
	}
	// Applying the other history can make new notes, such as copies of texts
	// that a deletion had not seen, so there is a second round.
	for range 2 {
		if err := send(stream, "Catalog", catalog); err != nil {
			return changed, false, err
		}
		remote, err := expect(stream, "Catalog")
		if err != nil {
			return changed, false, err
		}
		var moved int
		if catalog, moved, err = s.options.Vault.MergeCatalog(remote); err != nil {
			return changed, false, err
		}
		changed += moved
	}
	manifest, copied, err := s.options.Vault.Manifest()
	if err != nil {
		return changed, false, err
	}
	if err := send(stream, "Manifest", manifest); err != nil {
		return changed, false, err
	}
	var failed error
	for {
		packet, err := recvPacket(stream, maxPacketBytes, packetReadTimeout)
		if err != nil {
			return changed, copied, err
		}
		switch packet.Kind {
		case "Done":
			return changed, copied, failed
		case "Request":
			var request fileRequest
			if err := unmarshal(packet, &request); err != nil {
				return changed, copied, err
			}
			if !manifest.has(request.Path) {
				return changed, copied, errUnexpected
			}
			if err := s.sendFile(stream, manifest[request.Path]); err != nil {
				return changed, copied, err
			}
		default:
			did, again, err := s.receiveFile(packet, "", live)
			if errors.Is(err, errUnexpected) {
				return changed, copied, err
			}
			failed = errors.Join(failed, err) // the others can still arrive
			copied = copied || again
			if did {
				changed++
			}
		}
	}
}

// serveSync is the side that was dialed.
func (s *Service) serveSync(conn Conn, stream Stream, packet Packet) error {
	changed, copied, err := s.exchange(stream, packet.Body, s.inContact(conn.RemoteID()))
	if err != nil {
		conn.Close(1, "sync failed")
		return err
	}
	_ = stream.CloseWrite()
	s.linger(conn)
	conn.Close(0, "sync complete")
	id, name := conn.RemoteID(), ""
	s.mu.Lock()
	for _, peer := range s.peers {
		if peer.EndpointID == id {
			name = peer.Name
		}
	}
	s.mu.Unlock()
	s.finishSync(id, name, changed, copied)
	return nil
}

func (s *Service) exchange(stream Stream, remote json.RawMessage, live bool) (changed int, copied bool, err error) {
	for round := range 2 {
		if round > 0 {
			if remote, err = expect(stream, "Catalog"); err != nil {
				return changed, false, err
			}
		}
		merged, moved, err := s.options.Vault.MergeCatalog(remote)
		if err != nil {
			return changed, false, err
		}
		changed += moved
		if err := send(stream, "Catalog", merged); err != nil {
			return changed, false, err
		}
	}
	body, err := expect(stream, "Manifest")
	if err != nil {
		return changed, false, err
	}
	var theirs Manifest
	if err := json.Unmarshal(body, &theirs); err != nil {
		return changed, false, err
	}
	ours, copied, err := s.options.Vault.Manifest()
	if err != nil {
		return changed, false, err
	}
	give, take := missing(ours, theirs), missing(theirs, ours)
	slog.Debug("p2p: comparing vaults", "files", len(ours), "give", len(give), "take", len(take))
	var failed error
	for _, path := range give {
		if err := s.sendFile(stream, ours[path]); errors.Is(err, fs.ErrNotExist) {
			copied = true // renamed or deleted since it was listed
		} else if errors.Is(err, errUnreadable) {
			failed = errors.Join(failed, err)
		} else if err != nil {
			return changed, copied, err
		}
	}
	for _, path := range take {
		if err := send(stream, "Request", fileRequest{path}); err != nil {
			return changed, copied, err
		}
		packet, err := recvPacket(stream, maxPacketBytes, packetReadTimeout)
		if err != nil {
			return changed, copied, err
		}
		did, again, err := s.receiveFile(packet, path, live)
		if errors.Is(err, errUnexpected) {
			return changed, copied, err
		}
		failed = errors.Join(failed, err)
		copied = copied || again
		if did {
			changed++
		}
	}
	return changed, copied, errors.Join(send(stream, "Done", nil), failed)
}

var errUnreadable = errors.New("a listed file cannot be read")

// sendFile describes the bytes it sends: the file may have changed since it
// was listed.
func (s *Service) sendFile(stream Stream, meta FileMeta) error {
	id, data, err := s.options.Vault.Read(meta.Path)
	if err == nil && len(data) > MaxFileBytes {
		err = ErrPacketTooLarge
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errUnreadable, err)
	}
	meta.Size, meta.Hash = uint64(len(data)), hashOf(data)
	if isLinks(meta.Path) {
		return send(stream, "JsonPut", filePut{Meta: meta, JSON: data})
	}
	kind := "IdentifiedPut"
	if strings.HasPrefix(meta.Path, imagesPrefix) {
		kind = "ImagePut"
	}
	text := base64.StdEncoding.EncodeToString(data)
	return send(stream, kind, filePut{EntryID: id, Meta: meta, Base64: &text})
}

// receiveFile checks a file against its description before it reaches the vault.
// A packet that is no file, or not the one asked for, is errUnexpected.
func (s *Service) receiveFile(packet Packet, asked string, live bool) (changed, copied bool, err error) {
	var put filePut
	if packet.Body == nil || unmarshal(packet, &put) != nil || asked != "" && put.Meta.Path != asked {
		return false, false, errUnexpected
	}
	path := put.Meta.Path
	note := !strings.HasPrefix(path, ".lownotes/") || IsState(path)
	var data []byte
	switch {
	case packet.Kind == "JsonPut" && isLinks(path) && put.JSON != nil:
		data = bytes.Clone(put.JSON) // written anew there, so its hash says nothing
		return s.options.Vault.Write("", path, data, live)
	case packet.Kind == "IdentifiedPut" && note && put.EntryID != "" && put.Base64 != nil,
		packet.Kind == "ImagePut" && strings.HasPrefix(path, imagesPrefix) && put.Base64 != nil:
		if data, err = base64.StdEncoding.DecodeString(*put.Base64); err != nil {
			return false, false, err
		}
	default:
		return false, false, errUnexpected
	}
	if uint64(len(data)) != put.Meta.Size || hashOf(data) != put.Meta.Hash {
		return false, false, errors.New("a file does not match its description")
	}
	changed, copied, err = s.options.Vault.Write(put.EntryID, path, data, live)
	if errors.Is(err, ErrNeedsSync) { // a note made there meanwhile
		return changed, true, nil
	}
	return changed, copied, err
}
