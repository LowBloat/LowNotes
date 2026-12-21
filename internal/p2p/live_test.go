package p2p

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// memoryNotes is a vault where a "history" is an origin and a text: "seed|text".
type memoryNotes struct {
	mu    sync.Mutex
	notes map[string]string
}

func (m *memoryNotes) get(path string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.notes[path]
}
func (m *memoryNotes) set(path, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notes[path] = value
}
func origin(state string) string { o, _, _ := strings.Cut(state, "|"); return o }

func (m *memoryNotes) Merge(path string, state []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.notes[path]
	if !ok {
		return errors.New("no such note")
	}
	if origin(current) != origin(string(state)) {
		return ErrUnrelated
	}
	m.notes[path] = string(state)
	return nil
}
func (m *memoryNotes) State(path string) ([]byte, error) {
	if value := m.get(path); value != "" {
		return []byte(value), nil
	}
	return nil, errors.New("no such note")
}
func (m *memoryNotes) StateFile(path string) (string, []byte, error) {
	state, err := m.State(path)
	return "state/" + path, state, err
}
func (m *memoryNotes) SharesHistory(path string, file []byte) (bool, error) {
	state, err := m.State(path)
	return origin(string(state)) == origin(string(file)), err
}
func (m *memoryNotes) StateHashes() map[string]StateHash {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]StateHash{}
	for path, value := range m.notes {
		out[path] = StateHash{Name: "state/" + path, Hash: value}
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timeout: " + what)
		}
	}
}

func pairedDevices(t *testing.T, notesA, notesB map[string]string) (a, b *device) {
	t.Helper()
	a, b = newDevice(t, "A"), newDevice(t, "B")
	a.notes.notes, b.notes.notes = notesA, notesB
	a.SetPeers([]Peer{b.invite(t).Peer})
	b.SetPeers([]Peer{a.invite(t).Peer})
	return a, b
}

func (d *device) edit(path, value string) { d.notes.set(path, value); d.BroadcastNote(path) }

func (d *device) knows(peer *device, path string) bool {
	d.Service.mu.Lock()
	defer d.Service.mu.Unlock()
	l := d.links[peer.PairInfo().EndpointID]
	return l != nil && l.shared[path]
}

func TestLiveEditingReachesTheOtherDevice(t *testing.T) {
	a, b := pairedDevices(t,
		map[string]string{"same.md": "s|1", "other.md": "a|mine", "only-a.md": "x|1"},
		map[string]string{"same.md": "s|1", "other.md": "b|theirs"})
	a.edit("same.md", "s|2")
	eventually(t, "A to B", func() bool { return b.notes.get("same.md") == "s|2" })
	// The update also told B that the note is shared.
	b.edit("same.md", "s|3")
	eventually(t, "B to A", func() bool { return a.notes.get("same.md") == "s|3" })

	// Another note of the same name, and one the peer does not have, stay out.
	a.edit("other.md", "a|mine too")
	a.edit("only-a.md", "x|2")
	a.BroadcastPresence("same.md", []byte{1, 0, 255})
	event := b.await(t, "RemoteAwareness")
	if event.NotePath != "same.md" || !bytes.Equal(event.Update, []byte{1, 0, 255}) {
		t.Fatalf("presence: %+v", event)
	}
	if b.notes.get("other.md") != "b|theirs" || b.notes.get("only-a.md") != "" {
		t.Fatalf("notes of B changed: %v", b.notes.notes)
	}

	// More messages than the 100 streams a connection allows at once.
	for i := range 400 {
		a.BroadcastPresence("same.md", []byte{byte(i)})
		time.Sleep(time.Millisecond)
	}
	a.edit("same.md", "s|last")
	eventually(t, "after many messages", func() bool { return b.notes.get("same.md") == "s|last" })
}

func TestLiveEditingEndsWithThePairing(t *testing.T) {
	a, b := pairedDevices(t, map[string]string{"n.md": "s|1"}, map[string]string{"n.md": "s|1"})
	a.edit("n.md", "s|2")
	eventually(t, "first edit", func() bool { return b.notes.get("n.md") == "s|2" })
	b.SetPeers(nil) // while the connection is open
	a.edit("n.md", "s|3")
	time.Sleep(300 * time.Millisecond)
	if b.notes.get("n.md") != "s|2" {
		t.Fatal("a removed device still edits")
	}
	a.SetPeers(nil)
	a.mu.Lock()
	links := len(a.links)
	a.mu.Unlock()
	if links != 0 {
		t.Fatal("the removed device is still served")
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("P2P_DEBUG") != "" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	liveRetry, liveConfirm, dialTimeout = 300*time.Millisecond, 500*time.Millisecond, 2*time.Second
	os.Exit(m.Run())
}

func TestEditsWaitForAnAbsentDevice(t *testing.T) {
	a, b := pairedDevices(t, map[string]string{"n.md": "s|1"}, map[string]string{"n.md": "s|1"})
	a.edit("n.md", "s|2")
	eventually(t, "first edit", func() bool { return b.notes.get("n.md") == "s|2" })
	b.Stop()
	time.Sleep(200 * time.Millisecond) // A sees the connection close
	a.edit("n.md", "s|3")

	back := startDevice(t, b.options.Identity, b.notes)
	back.SetPeers([]Peer{a.invite(t).Peer})
	a.SetPeers([]Peer{back.invite(t).Peer}) // its port changed; the relay finds it in the real network
	eventually(t, "the edit made meanwhile", func() bool { return b.notes.get("n.md") == "s|3" })

	back.Stop()
	a.edit("n.md", "s|4")
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	a.Stop()
	if elapsed := time.Since(start); elapsed > 7*time.Second {
		t.Fatalf("stopping took %v with a device away", elapsed)
	}
}

// oldDevice is a paired v0.5 device: it speaks only what the Rust app does.
func oldDevice(t *testing.T, target *device) Transport {
	t.Helper()
	secret, _ := DecodeSecretKey(NewSecretKey())
	transport, err := BindLoopback(context.Background(), secret, alpnPair)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transport.Close() })
	target.SetPeers([]Peer{{Name: "old", EndpointID: transport.ID(), Ticket: transport.Ticket()}})
	return transport
}

func open(t *testing.T, transport Transport, target *device) (Conn, Stream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := transport.Dial(ctx, target.invite(t).Peer.Ticket, alpnPair)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := conn.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return conn, stream
}

func TestFileListOfAnOlderDeviceProvesSharedNotes(t *testing.T) {
	a := newDevice(t, "A")
	a.notes.notes = map[string]string{"same.md": "s|1", "edited.md": "e|1", "other.md": "a|1", "gone.md": "g|1", "closed.md": "c|1"}
	old := oldDevice(t, a)
	for _, path := range []string{"edited.md", "other.md", "gone.md"} {
		a.BroadcastPresence(path, []byte{1}) // open here, so worth asking about
	}
	theirs := map[string]string{"same.md": "s|1", "edited.md": "e|2", "other.md": "b|1", "closed.md": "c|2"}
	manifest := map[string]fileMeta{}
	for path, value := range theirs {
		manifest["state/"+path] = fileMeta{Path: "state/" + path, Hash: value}
	}
	conn, stream := open(t, old, a)
	if err := sendPacket(stream, "Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var asked []string
	for {
		packet, err := recvPacket(stream, maxPacketBytes, 5*time.Second)
		if err != nil {
			break
		}
		var request fileRequest
		if packet.Kind != "Request" || unmarshal(packet, &request) != nil {
			t.Fatalf("a v0.5 device got %s", packet.Kind)
		}
		asked = append(asked, request.Path)
		path := strings.TrimPrefix(request.Path, "state/")
		if err := sendPacket(stream, "Put", filePut{Meta: manifest[request.Path], Content: []byte(theirs[path])}); err != nil {
			t.Fatal(err)
		}
	}
	awaitClosed(t, conn)
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"state/edited.md", "state/other.md"}) {
		t.Fatalf("asked for %v", asked)
	}
	a.Service.mu.Lock()
	shared := slices.Sorted(maps.Keys(a.links[old.ID()].shared))
	a.Service.mu.Unlock()
	if !slices.Equal(shared, []string{"edited.md", "same.md"}) {
		t.Fatalf("shared: %v", shared)
	}
}

func TestLivePacketsMatchRust(t *testing.T) {
	var out bytes.Buffer
	if err := sendPacket(&out, "CrdtUpdate", livePacket{"a.md", []byte{0, 7, 255}}); err != nil {
		t.Fatal(err)
	}
	if got := out.String()[4:]; got != `{"CrdtUpdate":{"note_path":"a.md","update":[0,7,255]}}` {
		t.Fatal(got)
	}
	for text, want := range map[string]Numbers{"[]": {}, "[0]": {0}, "[ 1,\n22, 255 ]": {1, 22, 255}} {
		var got Numbers
		if err := json.Unmarshal([]byte(text), &got); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: %v %v", text, got, err)
		}
	}
	for _, text := range []string{`"AAEC"`, "[256]", "[-1]", "[1.5]", "[[1]]", "{}", "null", "[true]"} {
		var got Numbers
		if err := json.Unmarshal([]byte(text), &got); err == nil {
			t.Fatalf("%s accepted as %v", text, got)
		}
	}
}

func TestBadLiveMessagesAreIgnored(t *testing.T) {
	a := newDevice(t, "A")
	a.notes.notes = map[string]string{"n.md": "s|1"}
	old := oldDevice(t, a)
	conn, stream := open(t, old, a)
	send := func(kind string, body any) {
		t.Helper()
		if err := sendPacket(stream, kind, body); err != nil {
			t.Fatal(err)
		}
		_ = stream.CloseWrite()
		var err error
		if stream, err = conn.OpenStream(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	send("CrdtUpdate", livePacket{"missing.md", []byte("s|2")})
	send("CrdtUpdate", map[string]any{"note_path": "n.md", "update": "not a list"})
	send("Awareness", livePacket{"n.md", make([]byte, maxPresenceBytes+1)})
	send("Delete", map[string]string{"path": "n.md"})
	send("CrdtUpdate", livePacket{"n.md", []byte("s|2")})
	eventually(t, "the good message after the bad ones", func() bool { return a.notes.get("n.md") == "s|2" })
	if a.notes.get("missing.md") != "" {
		t.Fatal("created a note")
	}

	// A device that is not paired gets nothing.
	for _, kind := range []string{"CrdtUpdate", "Awareness", "Request", "Manifest"} {
		_, conn, stream := stranger(t, a)
		_ = sendPacket(stream, kind, map[string]any{"note_path": "n.md", "path": "n.md", "update": []int{1}})
		awaitClosed(t, conn)
	}
	if a.notes.get("n.md") != "s|2" {
		t.Fatal("a stranger changed a note")
	}
}
