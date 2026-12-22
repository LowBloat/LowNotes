package p2p

import (
	"bytes"
	"context"
	"encoding/base64"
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

// memoryVault has notes whose identity is their first path, and whose texts
// merge by taking the greater one. A deleted note has the text "-".
type memoryVault struct {
	mu     sync.Mutex
	notes  map[string]string
	writes int
}

func (m *memoryVault) written() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writes
}

func (m *memoryVault) get(path string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.notes[path]
}

func (m *memoryVault) all() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.notes)
}

func (m *memoryVault) set(path, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notes[path] = value
}

func (m *memoryVault) Catalog() (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	known := map[string]bool{}
	for path, text := range m.notes {
		known[path] = text != "-"
	}
	return json.Marshal(known)
}

func (m *memoryVault) MergeCatalog(remote json.RawMessage) (json.RawMessage, int, error) {
	var theirs map[string]bool
	if err := json.Unmarshal(remote, &theirs); err != nil {
		return nil, 0, err
	}
	changed := 0
	m.mu.Lock()
	for path, live := range theirs {
		if text, ok := m.notes[path]; !live && text != "-" {
			m.notes[path] = "-"
			changed++
		} else if !ok {
			m.notes[path] = ""
		}
	}
	m.mu.Unlock()
	raw, err := m.Catalog()
	return raw, changed, err
}

func (m *memoryVault) Manifest() (Manifest, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := Manifest{}
	for path, text := range m.notes {
		if text != "-" && text != "" {
			list[statePath(path)] = FileMeta{Path: statePath(path), Hash: hashOf([]byte(path + "\n" + text))}
			list[path] = FileMeta{Path: path, Modified: 5, Hash: hashOf([]byte(text))}
		}
	}
	return list, false, nil
}

func (m *memoryVault) Read(path string) (string, []byte, error) {
	for note, text := range m.all() {
		if statePath(note) == path {
			return hashOf([]byte(note)), []byte(note + "\n" + text), nil
		}
	}
	return "", nil, errors.New("no such file")
}

func (m *memoryVault) Write(id, path string, data []byte, _ bool) (bool, bool, error) {
	note, text, _ := strings.Cut(string(data), "\n")
	if id != hashOf([]byte(note)) || path != statePath(note) {
		return false, false, errors.New("wrong identity")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	if text == "broken" {
		return false, false, errors.New("broken file")
	}
	if old, ok := m.notes[note]; !ok {
		return false, false, ErrNeedsSync
	} else if text <= old {
		return false, false, nil
	}
	m.notes[note] = text
	return true, false, nil
}

func (m *memoryVault) State(path string) (string, []byte, error) {
	text := m.get(path)
	if text == "" || text == "-" {
		return "", nil, errors.New("no such note")
	}
	return hashOf([]byte(path)), []byte(path + "\n" + text), nil
}

func (m *memoryVault) Merge(id, path string, update []byte) error {
	_, _, err := m.Write(id, statePath(path), update, true)
	return err
}

func TestMain(m *testing.M) {
	if os.Getenv("P2P_DEBUG") != "" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	liveRetry, liveConfirm, dialTimeout, syncInterval, syncRetry = 300*time.Millisecond, 500*time.Millisecond, 2*time.Second, 2*time.Second, 100*time.Millisecond
	os.Exit(m.Run())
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

func (d *device) synced(other *device) bool {
	d.Service.mu.Lock()
	defer d.Service.mu.Unlock()
	l := d.links[other.PairInfo().EndpointID]
	return l != nil && l.synced
}

func TestVaultsBecomeEqual(t *testing.T) {
	notesA, notesB := map[string]string{"same.md": "1", "newer.md": "2", "gone.md": "-"}, map[string]string{"same.md": "1", "newer.md": "1", "gone.md": "1"}
	for i := range 40 {
		notesA["a"+string(rune('0'+i))+".md"] = strings.Repeat("a", i+1)
		notesB["b"+string(rune('0'+i))+".md"] = strings.Repeat("b", i+1)
	}
	a, b := pairedDevices(t, notesA, notesB)
	eventually(t, "the same notes", func() bool { return len(a.notes.all()) == 83 && maps.Equal(a.notes.all(), b.notes.all()) })
	if a.notes.get("gone.md") != "-" || a.notes.get("newer.md") != "2" {
		t.Fatal(a.notes.all())
	}
	if event := b.await(t, "Synced"); event.Peer != "A" || event.Changed == nil {
		t.Fatalf("%+v", event)
	}

	// Later edits are live, and one of them does not move the other files again.
	eventually(t, "both synchronized", func() bool { return a.synced(b) && b.synced(a) })
	// Both devices dial at the start: the files of the second exchange may still
	// be on their way when the first one is over.
	before := b.notes.written()
	for calm := time.Now(); time.Since(calm) < 150*time.Millisecond; time.Sleep(5 * time.Millisecond) {
		if now := b.notes.written(); now != before {
			before, calm = now, time.Now()
		}
	}
	a.edit("same.md", "3")
	eventually(t, "A to B", func() bool { return b.notes.get("same.md") == "3" })
	b.edit("same.md", "4")
	eventually(t, "B to A", func() bool { return a.notes.get("same.md") == "4" })
	if written := b.notes.written() - before; written > 5 {
		t.Fatalf("%d files for one edit", written)
	}
	a.BroadcastPresence("same.md", []byte{1, 0, 255})
	event := b.await(t, "RemoteAwareness")
	if event.NotePath != "same.md" || !bytes.Equal(event.Update, []byte{1, 0, 255}) {
		t.Fatalf("presence: %+v", event)
	}

	// More messages than the 100 streams a connection allows at once.
	for i := range 400 {
		a.BroadcastPresence("same.md", []byte{byte(i)})
		time.Sleep(time.Millisecond)
	}
	a.edit("same.md", "5")
	eventually(t, "after many messages", func() bool { return b.notes.get("same.md") == "5" })

	// Structure needs a synchronization, now or in the next period.
	a.notes.set("new.md", "1")
	a.SyncNow()
	eventually(t, "a new note", func() bool { return b.notes.get("new.md") == "1" })
	b.notes.set("new.md", "-")
	eventually(t, "a deletion nobody announced", func() bool { return a.notes.get("new.md") == "-" })
}

func TestAThirdDeviceGetsWhatASecondOneReceived(t *testing.T) {
	a, b, c := newDevice(t, "A"), newDevice(t, "B"), newDevice(t, "C")
	c.notes.notes = map[string]string{"c.md": "1"}
	a.SetPeers([]Peer{b.invite(t).Peer})
	b.SetPeers([]Peer{a.invite(t).Peer, c.invite(t).Peer})
	c.SetPeers([]Peer{b.invite(t).Peer})
	eventually(t, "C to A through B", func() bool { return a.notes.get("c.md") == "1" })
}

func TestPairingStartsASynchronization(t *testing.T) {
	a, b := newDevice(t, "A"), newDevice(t, "B")
	a.notes.set("a.md", "1")
	b.notes.set("b.md", "1")
	if err := b.RequestPair(a.invite(t)); err != nil {
		t.Fatal(err)
	}
	a.AnswerPair(a.await(t, "PairRequested").RequestID, true)
	eventually(t, "both notes", func() bool { return a.notes.get("b.md") == "1" && b.notes.get("a.md") == "1" })
}

func TestSynchronizationEndsWithThePairing(t *testing.T) {
	a, b := pairedDevices(t, map[string]string{"n.md": "1"}, map[string]string{})
	eventually(t, "first note", func() bool { return b.notes.get("n.md") == "1" && a.synced(b) })
	b.SetPeers(nil) // while the connection is open
	a.edit("n.md", "2")
	a.SyncNow()
	time.Sleep(300 * time.Millisecond)
	if b.notes.get("n.md") != "1" {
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

func TestEditsWaitForAnAbsentDevice(t *testing.T) {
	a, b := pairedDevices(t, map[string]string{"n.md": "1"}, map[string]string{"n.md": "1"})
	eventually(t, "both synchronized", func() bool { return a.synced(b) && b.synced(a) })
	a.edit("n.md", "2")
	eventually(t, "first edit", func() bool { return b.notes.get("n.md") == "2" })
	b.Stop()
	time.Sleep(200 * time.Millisecond) // A sees the connection close
	a.edit("n.md", "3")
	if event := a.await(t, "Error"); event.Message != "errors.syncFailed" || event.Peer != "B" {
		t.Fatalf("%+v", event)
	}
	back := startDevice(t, b.options.Identity, b.notes)
	back.SetPeers([]Peer{a.invite(t).Peer})
	eventually(t, "the edit made meanwhile", func() bool { return b.notes.get("n.md") == "3" })
	a.SetPeers(nil)
	a.SetPeers([]Peer{back.invite(t).Peer}) // its port changed; the relay finds it in the real network
	eventually(t, "synchronized again", func() bool { return a.synced(back) })

	back.Stop()
	a.edit("n.md", "4")
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	a.Stop()
	if elapsed := time.Since(start); elapsed > 7*time.Second {
		t.Fatalf("stopping took %v with a device away", elapsed)
	}
	// One notice for one absence, not one for each attempt.
	for len(a.events) > 0 {
		if event := <-a.events; event.Type == "Error" && event.Peer != "B" {
			t.Fatalf("%+v", event)
		}
	}
}

func TestNetworkChangeReconnectsAtOnce(t *testing.T) {
	a, b := pairedDevices(t, map[string]string{"n.md": "1"}, map[string]string{"n.md": "1"})
	eventually(t, "both synchronized", func() bool { return a.synced(b) && b.synced(a) })
	b.Stop()
	back := startDevice(t, b.options.Identity, b.notes)
	back.SetPeers([]Peer{a.invite(t).Peer})
	defer func(before time.Duration) { dialTimeout = before }(dialTimeout)
	dialTimeout = time.Minute
	a.SyncNow() // dials where the device no longer is
	eventually(t, "the dial", func() bool {
		a.Service.mu.Lock()
		defer a.Service.mu.Unlock()
		l := a.links[b.PairInfo().EndpointID]
		l.failures, l.due = 9, time.Now().Add(time.Hour)
		return l.abort != nil
	})
	time.Sleep(50 * time.Millisecond)
	a.SetPeers([]Peer{back.invite(t).Peer})
	start := time.Now()
	a.reconnect()
	eventually(t, "synchronized again", func() bool { return a.synced(back) })
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v", elapsed)
	}
}

func TestSleepIsNoticed(t *testing.T) {
	last := time.Now()
	for gap, want := range map[time.Duration]bool{localAddrInterval: false, 20 * time.Second: false, time.Minute: true, 9 * time.Hour: true, -time.Hour: false} {
		if wasAsleep(last, last.Add(gap)) != want {
			t.Errorf("%v", gap)
		}
	}
}

// scripted is a paired device that sends whatever a test tells it to.
func scripted(t *testing.T, target *device) Transport {
	t.Helper()
	secret, _ := DecodeSecretKey(NewSecretKey())
	transport, err := BindLoopback(context.Background(), secret, alpnPair, alpnSync)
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
	conn, err := transport.Dial(ctx, target.invite(t).Peer.Ticket, alpnSync)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := conn.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return conn, stream
}

func put(note, text string) filePut {
	data := []byte(note + "\n" + text)
	encoded := base64.StdEncoding.EncodeToString(data)
	return filePut{hashOf([]byte(note)), FileMeta{Path: statePath(note), Size: uint64(len(data)), Hash: hashOf(data)}, &encoded, nil}
}

func TestSessionStepByStep(t *testing.T) {
	a := newDevice(t, "A")
	a.notes.notes = map[string]string{"mine.md": "1", "same.md": "1"}
	old := scripted(t, a)
	conn, stream := open(t, old, a)
	exchange := func(kind string, body any, want string) Packet {
		t.Helper()
		if err := sendPacket(stream, kind, body); err != nil {
			t.Fatal(err)
		}
		packet, err := recvPacket(stream, maxPacketBytes, 5*time.Second)
		if err != nil || packet.Kind != want {
			t.Fatalf("%s instead of %s: %v", packet.Kind, want, err)
		}
		return packet
	}
	known := map[string]bool{"same.md": true, "x.md": true, "y.md": true, "z.md": true}
	exchange("Catalog", known, "Catalog")
	exchange("Catalog", known, "Catalog")
	theirs := &memoryVault{notes: map[string]string{"same.md": "1", "x.md": "broken", "y.md": "1", "z.md": "1"}}
	manifest, _, _ := theirs.Manifest()
	var given filePut
	if err := unmarshal(exchange("Manifest", manifest, "IdentifiedPut"), &given); err != nil || given.Meta.Path != statePath("mine.md") || given.EntryID != hashOf([]byte("mine.md")) {
		t.Fatalf("%+v %v", given, err)
	}
	// A file that cannot be stored must not stop the others.
	asked := 0
	for {
		packet, err := recvPacket(stream, maxPacketBytes, 5*time.Second)
		if err != nil {
			break // ends without Done: the session failed as a whole
		}
		if packet.Kind == "Done" {
			break
		}
		var request fileRequest
		if packet.Kind != "Request" || unmarshal(packet, &request) != nil {
			t.Fatalf("got %s", packet.Kind)
		}
		for note, text := range theirs.notes {
			if statePath(note) == request.Path {
				asked++
				if err := sendPacket(stream, "IdentifiedPut", put(note, text)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	awaitClosed(t, conn)
	if asked != 3 || a.notes.get("y.md") != "1" || a.notes.get("z.md") != "1" {
		t.Fatal(asked, a.notes.all())
	}
}

func TestBadMessagesAreRefused(t *testing.T) {
	a := newDevice(t, "A")
	a.notes.notes = map[string]string{"n.md": "1"}
	old := scripted(t, a)
	a.Service.mu.Lock()
	a.links[old.ID()].synced = true // as after a synchronization
	a.Service.mu.Unlock()
	edit := func(id, note, text string) noteEdit {
		return noteEdit{hashOf([]byte(id)), note, base64.StdEncoding.EncodeToString([]byte(note + "\n" + text))}
	}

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
	send("Awareness", livePacket{"n.md", make([]byte, maxPresenceBytes+1)})
	send("IdentifiedCrdt", edit("other.md", "n.md", "9"))
	send("IdentifiedCrdt", map[string]any{"entry_id": 1})
	send("IdentifiedCrdt", noteEdit{hashOf([]byte("n.md")), "n.md", "not base64!"})
	send("CrdtUpdate", livePacket{"n.md", []byte("n.md\n9")})
	send("Delete", map[string]string{"path": "n.md"})
	a.Service.mu.Lock()
	a.links[old.ID()].synced = true
	a.Service.mu.Unlock()
	send("IdentifiedCrdt", edit("n.md", "n.md", "2"))
	eventually(t, "the good message after the bad ones", func() bool { return a.notes.get("n.md") == "2" })

	// Files are checked before they reach the vault.
	good := put("n.md", "3")
	text := "x"
	for name, bad := range map[string]Packet{
		"hash":        must(newPacket("IdentifiedPut", filePut{good.EntryID, FileMeta{Path: good.Meta.Path, Size: good.Meta.Size, Hash: hashOf(nil)}, good.Base64, nil})),
		"size":        must(newPacket("IdentifiedPut", filePut{good.EntryID, FileMeta{Path: good.Meta.Path, Size: 1, Hash: good.Meta.Hash}, good.Base64, nil})),
		"no identity": must(newPacket("IdentifiedPut", filePut{"", good.Meta, good.Base64, nil})),
		"no content":  must(newPacket("IdentifiedPut", filePut{good.EntryID, good.Meta, nil, nil})),
		"as image":    must(newPacket("ImagePut", good)),
		"as json":     must(newPacket("JsonPut", filePut{Meta: good.Meta, JSON: json.RawMessage("{}")})),
		"settings":    must(newPacket("IdentifiedPut", filePut{good.EntryID, FileMeta{Path: ".lownotes/catalog.json"}, &text, nil})),
		"old put":     must(newPacket("Put", map[string]any{"meta": good.Meta, "content": []int{1}})),
		"done":        {Kind: "Done"},
	} {
		if changed, _, err := a.receiveFile(bad, "", true); err == nil || changed || a.notes.get("n.md") != "2" {
			t.Errorf("%s was accepted", name)
		}
	}
	packet := must(newPacket("IdentifiedPut", good))
	if _, _, err := a.receiveFile(packet, statePath("other.md"), true); !errors.Is(err, errUnexpected) {
		t.Error("took a file it had not asked for")
	}
	if changed, _, err := a.receiveFile(packet, good.Meta.Path, true); err != nil || !changed {
		t.Fatal(err)
	}

	// A device that is not paired gets nothing.
	for _, kind := range []string{"IdentifiedCrdt", "Awareness", "Request", "Manifest", "Catalog"} {
		_, conn, stream := stranger(t, a, alpnSync)
		_ = sendPacket(stream, kind, map[string]any{"note_path": "n.md", "path": "n.md", "n.md": false})
		awaitClosed(t, conn)
	}
	if a.notes.get("n.md") != "3" {
		t.Fatal("a stranger changed a note")
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestWhatIsMissing(t *testing.T) {
	file := func(path, hash string, modified uint64) FileMeta { return FileMeta{path, modified, 1, hash} }
	list := func(files ...FileMeta) Manifest {
		m := Manifest{}
		for _, f := range files {
			m[f.Path] = f
		}
		return m
	}
	image := imagesPrefix + "x.png"
	from := list(file("a.md", "1", 9), file(statePath("a.md"), "1", 0), file("old.md", "1", 1), file("new.md", "1", 9),
		file(linksPath, "1", 9), file(linkSetPath, "1", 0), file(image, "x", 0))
	to := list(file("a.md", "2", 1), file("old.md", "2", 5), file("new.md", "2", 5), file(linksPath, "2", 1), file(linkSetPath, "2", 5))
	if got, want := missing(from, to), []string{statePath("a.md"), image, linkSetPath, "new.md"}; !slices.Equal(got, want) {
		t.Fatalf("%q instead of %q", got, want)
	}
	delete(to, linkSetPath) // an older device has only the list
	if got := missing(from, to); !slices.Contains(got, linksPath) {
		t.Fatalf("%q", got)
	}
	if got := missing(from, from); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestPacketsMatchRust(t *testing.T) {
	text := "AAf/"
	meta := FileMeta{"a.md", 1, 3, "h"}
	const description = `"meta":{"path":"a.md","modified_ms":1,"size":3,"hash":"h"}`
	for want, body := range map[string]any{
		`{"Awareness":{"note_path":"a.md","update":[0,7,255]}}`:                           livePacket{"a.md", []byte{0, 7, 255}},
		`{"IdentifiedCrdt":{"entry_id":"id","note_path":"a.md","update_base64":"AAf/"}}`:  noteEdit{"id", "a.md", text},
		`{"IdentifiedPut":{"entry_id":"id",` + description + `,"content_base64":"AAf/"}}`: filePut{"id", meta, &text, nil},
		`{"ImagePut":{` + description + `,"content_base64":"AAf/"}}`:                      filePut{"", meta, &text, nil},
		`{"JsonPut":{` + description + `,"content":{"version":1}}}`:                       filePut{"", meta, nil, json.RawMessage(`{"version":1}`)},
		`{"Manifest":{"a.md":{"path":"a.md","modified_ms":1,"size":3,"hash":"h"}}}`:       Manifest{"a.md": meta},
		`{"Request":{"path":"a.md"}}`:                                                     fileRequest{"a.md"},
	} {
		kind, _, _ := strings.Cut(want[2:], `"`)
		var out bytes.Buffer
		if err := sendPacket(&out, kind, body); err != nil {
			t.Fatal(err)
		}
		if got := out.String()[4:]; got != want {
			t.Errorf("%s\ninstead of %s", got, want)
		}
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
