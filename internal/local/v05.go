package local

import (
	"os"
	"path/filepath"
	"runtime"
)

// v05Folders are the ones that the Rust library "directories" gives to v0.5.
func v05Folders() (config, data string) {
	return foldersOf(runtime.GOOS, os.Getenv, homeDir())
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return os.TempDir()
	}
	return home
}

func foldersOf(system string, env func(string) string, home string) (config, data string) {
	// base is a variable with a full path, or the usual place in the home folder.
	base := func(variable string, usual ...string) string {
		if dir := env(variable); filepath.IsAbs(dir) {
			return dir
		}
		return filepath.Join(append([]string{home}, usual...)...)
	}
	switch system {
	case "windows":
		return filepath.Join(base("APPDATA", "AppData", "Roaming"), "lowbloat", "lownotes", "config"),
			filepath.Join(base("LOCALAPPDATA", "AppData", "Local"), "lowbloat", "lownotes", "data")
	case "darwin":
		support := filepath.Join(home, "Library", "Application Support", "dev.lowbloat.lownotes")
		return support, support
	}
	return filepath.Join(base("XDG_CONFIG_HOME", ".config"), "lownotes"), filepath.Join(base("XDG_DATA_HOME", ".local", "share"), "lownotes")
}
