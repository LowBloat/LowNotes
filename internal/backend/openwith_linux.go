package backend

import (
	"os"
	"os/exec"
	"path/filepath"

	"lownotes/internal/local"
)

const menuSupported = true

func applicationsFolder() (string, error) {
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		return filepath.Join(data, "applications"), nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "applications"), err
}

func addMenuEntries(program, label string) error {
	folder, err := applicationsFolder()
	if err != nil {
		return err
	}
	file, entry := filepath.Join(folder, "lownotes-open-with.desktop"), []byte(desktopEntry(program, label))
	if current, err := os.ReadFile(file); err == nil && string(current) == string(entry) {
		return nil
	}
	if err := writeAtomic(file, entry); err != nil {
		return err
	}
	refreshMenus(folder)
	return nil
}

func removeMenuEntries() error {
	folder, err := applicationsFolder()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(folder, "lownotes-open-with.desktop")); err != nil && !os.IsNotExist(err) {
		return err
	}
	refreshMenus(folder)
	return nil
}

// refreshMenus is for desktops that only read a cache; the tool is optional.
func refreshMenus(folder string) {
	refresh := exec.Command("update-desktop-database", folder)
	refresh.Env = local.SystemEnvironment()
	_ = refresh.Run()
}
