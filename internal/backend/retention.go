package backend

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// Versions and trash stay forever unless the user chose a number of days for
// this vault. What expires must also be known to every paired device, and
// anything unexpected is left alone. Same file as retention.rs.

const (
	retentionFile  = ".lownotes/history-settings.json"
	retentionEvery = 15 * time.Minute
)

type retentionPolicy struct {
	VersionsDays *uint32 `json:"versions_days"`
	TrashDays    *uint32 `json:"trash_days"`
}

type storedRetention struct {
	Version uint8           `json:"version"`
	Policy  retentionPolicy `json:"policy"`
}

type cleanupReport struct {
	Versions  int `json:"versions"`
	Archives  int `json:"archives"`
	Protected int `json:"protected"`
}

func (p retentionPolicy) validate() error {
	for _, days := range []*uint32{p.VersionsDays, p.TrashDays} {
		if days != nil && (*days == 0 || *days > 36_500) {
			return cmdError("history.invalidRetention")
		}
	}
	return nil
}

func parseRetention(data []byte) (stored storedRetention, err error) {
	if err := json.Unmarshal(data, &stored); err != nil {
		return stored, err
	}
	if stored.Version != 1 {
		return stored, errors.New("invalid retention settings")
	}
	return stored, stored.Policy.validate()
}

func validRetention(data []byte) bool { _, err := parseRetention(data); return err == nil }

func (f *files) retention() (retentionPolicy, error) {
	data, err := readValidated(f.path(retentionFile), validRetention)
	if err != nil || data == nil {
		return retentionPolicy{}, err
	}
	stored, err := parseRetention(data)
	return stored.Policy, err
}

func (f *files) saveRetention(policy retentionPolicy) error {
	if err := policy.validate(); err != nil {
		return err
	}
	data, err := toJSON(storedRetention{1, policy}, false)
	if err != nil {
		return err
	}
	return writeValidated(f.path(retentionFile), data, validRetention)
}

// isLink includes junctions, which Windows does not report as symbolic links.
func isLink(mode fs.FileMode) bool { return mode&(fs.ModeSymlink|fs.ModeIrregular) != 0 }

// ownFolder tells whether nothing between the vault and a folder, or inside it,
// leads elsewhere.
func ownFolder(root, folder string) bool {
	for at := folder; at != root; at = filepath.Dir(at) {
		if info, err := os.Lstat(at); err != nil || isLink(info.Mode()) || at == filepath.Dir(at) {
			return false
		}
	}
	return filepath.WalkDir(folder, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && isLink(entry.Type()) {
			err = errors.New("link")
		}
		return err
	}) == nil
}

// cleanHistory finds what expired and, with apply, removes it for good.
func (f *files) cleanHistory(peers []string, apply bool, now uint64) (cleanupReport, error) {
	var report cleanupReport
	policy, err := f.retention()
	if err != nil {
		return report, err
	}
	cutoff := func(days uint32) uint64 {
		if age := uint64(days) * 86_400_000; age < now {
			return now - age
		}
		return 0
	}
	if policy.VersionsDays != nil {
		if err := f.expireVersions(cutoff(*policy.VersionsDays), apply, &report); err != nil {
			return report, err
		}
	}
	if policy.TrashDays != nil {
		err = f.expireTrash(cutoff(*policy.TrashDays), peers, apply, &report)
	}
	return report, err
}

func (f *files) expireVersions(cutoff uint64, apply bool, report *cleanupReport) error {
	notes, err := os.ReadDir(f.path(versionsFolder))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, note := range notes {
		if !isHexID(note.Name()) {
			continue
		}
		folder := filepath.Join(f.path(versionsFolder), note.Name())
		if !ownFolder(f.root, folder) {
			report.Protected++
			continue
		}
		files, err := versionFiles(folder)
		if err != nil {
			return err
		}
		for _, file := range files {
			version, err := readVersion(file)
			if err != nil {
				report.Protected++
				continue
			}
			if version.CreatedMs >= cutoff {
				continue
			}
			report.Versions++
			if apply {
				delete(f.kept, note.Name())
				if err := removeJournal(file); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (f *files) expireTrash(cutoff uint64, peers []string, apply bool, report *cleanupReport) error {
	current, err := f.catalog()
	if err != nil {
		return err
	}
	for _, folder := range journalFolders(f.trash("")) {
		record := filepath.Base(folder)
		if known := f.records[record]; len(known) > 0 && uint64(known[0].createdMs) >= cutoff {
			continue
		}
		if !ownFolder(f.root, folder) {
			report.Protected++
			continue
		}
		intent, err := readStructure(folder)
		if err != nil || intent == nil {
			report.Protected++
			continue
		}
		if uint64(intent.CreatedMs) >= cutoff {
			continue
		}
		if exists(filepath.Join(folder, "external")) || !f.canForget(folder, intent, current, peers) {
			report.Protected++
			continue
		}
		report.Archives++
		if apply {
			delete(f.records, record)
			if err := removeAll(folder); err != nil {
				return err
			}
		}
	}
	return nil
}

// canForget tells whether every paired device knows of the deletions in a trash
// record, and whether what is in it is what the record says.
func (f *files) canForget(folder string, intent *structureIntent, current *catalog, peers []string) bool {
	for _, item := range intent.Items {
		if item.New != "" {
			continue
		}
		for deletion := range intent.resolved[item.ID].deletions {
			for _, peer := range peers {
				if !current.Acknowledgements[peer].has(deletion) {
					return false
				}
			}
		}
		content, err := f.checkTrashed(trashedItem{record: filepath.Base(folder), item: item})
		if err != nil {
			return false
		}
		if !item.IsDir {
			if doc, err := readSavedDoc(folder, item); err != nil || textOf(doc) != content {
				return false
			}
		}
	}
	return true
}

// vaultPeers are the devices paired with a vault.
func (a *App) vaultPeers(id string) []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var peers []string
	if vault := a.settings.vault(id); vault != nil {
		for _, peer := range vault.Peers {
			peers = append(peers, peer.EndpointID)
		}
	}
	return peers
}

// KeepRetention removes what expired in the open vault, now and then, until
// the app ends.
func (a *App) KeepRetention() {
	for ; ; time.Sleep(retentionEvery) {
		v, err := a.active()
		if err != nil {
			continue // no vault yet
		}
		err = v.do(func(f *files) error {
			report, err := f.cleanHistory(a.vaultPeers(v.id), true, nowMs())
			if err == nil && report != (cleanupReport{}) {
				slog.Info("history: expired", "versions", report.Versions, "archives", report.Archives, "protected", report.Protected)
			}
			return err
		})
		if err != nil {
			slog.Warn("history: could not remove what expired", "error", err)
		}
	}
}
