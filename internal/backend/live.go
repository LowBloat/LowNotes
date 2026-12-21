package backend

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"lukechampine.com/blake3"

	"lownotes/internal/p2p"
)

// broadcastNote sends a changed note to the paired devices of its vault.
func (a *App) broadcastNote(vaultID, path string) {
	if service := a.network.Load(); service != nil && service.VaultID() == vaultID {
		service.BroadcastNote(path)
	}
}

// liveNotes implements p2p.Notes for the vault a service was started with,
// even while the app is switching to another one.
type liveNotes struct {
	app           *App
	root, vaultID string
}

// check accepts only the exact path of an existing note. Another spelling of
// it (case, separators) would give one file two histories.
func (n *liveNotes) check(path string) error {
	if !isMarkdown(path) || strings.Contains(path, "\\") {
		return cmdError("errors.unexpectedPacketSync")
	}
	folder := n.root
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || strings.HasPrefix(segment, ".") {
			return cmdError("errors.hiddenPath")
		}
		entries, err := os.ReadDir(folder)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
			return e.Name() == segment && e.Type()&os.ModeSymlink == 0
		}) {
			return cmdError("errors.sourceNotFound")
		}
		folder = filepath.Join(folder, segment)
	}
	return nil
}

func (n *liveNotes) State(path string) ([]byte, error) {
	if err := n.check(path); err != nil {
		return nil, err
	}
	return n.app.crdt.state(n.root, path)
}

func (n *liveNotes) StateFile(path string) (string, []byte, error) {
	state, err := n.State(path)
	if err != nil {
		return "", nil, err
	}
	return stateRelative(path), encodeStateFile(path, state), nil
}

func (n *liveNotes) SharesHistory(path string, file []byte) (bool, error) {
	theirs, err := decodeStateFile(path, file)
	if err != nil {
		return false, err
	}
	ours, err := n.State(path)
	if err != nil {
		return false, err
	}
	return sharesHistory(ours, theirs)
}

// sharesHistory tells whether two full states grew from the same note: some
// device wrote in both. A note nobody wrote in yet goes with any other.
func sharesHistory(ours, theirs []byte) (bool, error) {
	a, err := docFromState(ours)
	if err != nil {
		return false, err
	}
	b, err := docFromState(theirs)
	if err != nil {
		return false, err
	}
	if pending := b.PendingStats(); pending.Items > 0 || pending.DeleteRanges > 0 {
		return false, cmdError("incomplete CRDT state")
	}
	mine, other := a.StateVector(), b.StateVector()
	for client := range mine {
		if _, both := other[client]; both {
			return true, nil
		}
	}
	return len(mine) == 0 || len(other) == 0, nil
}

func (n *liveNotes) Merge(path string, update []byte) error {
	ours, err := n.State(path)
	if err != nil {
		return err
	}
	shared, err := sharesHistory(ours, update)
	if err != nil {
		return err
	}
	if !shared {
		return p2p.ErrUnrelated
	}
	state, changed, err := n.app.crdt.applyUpdate(n.root, path, update)
	if err != nil || !changed {
		return err
	}
	n.app.emitCrdt(n.vaultID, path, state)
	return nil
}

func (n *liveNotes) StateHashes() map[string]p2p.StateHash {
	out := map[string]p2p.StateHash{}
	for _, path := range markdownUnder(n.root, "") {
		name := stateRelative(path)
		data, err := os.ReadFile(filepath.Join(n.root, filepath.FromSlash(name)))
		if err != nil {
			continue // never opened here
		}
		sum := blake3.Sum256(data)
		out[path] = p2p.StateHash{Name: name, Hash: hex.EncodeToString(sum[:])}
	}
	return out
}
