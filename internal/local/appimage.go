package local

import (
	"os"
	"strings"
)

// SystemEnvironment is for the programs of the system that LowNotes starts. The start
// script of an AppImage puts its own libraries first, with which a browser may not run.
func SystemEnvironment() []string {
	return withoutAppDir(os.Environ(), os.Getenv("APPDIR"))
}

func withoutAppDir(environment []string, appDir string) []string {
	if appDir == "" {
		return environment
	}
	var clean []string
	for _, entry := range environment {
		name, value, _ := strings.Cut(entry, "=")
		var kept []string
		for _, part := range strings.Split(value, ":") {
			if part != appDir && !strings.HasPrefix(part, appDir+"/") {
				kept = append(kept, part)
			}
		}
		if len(kept) > 0 {
			clean = append(clean, name+"="+strings.Join(kept, ":"))
		}
	}
	return clean
}

// LaunchFolder is the one that the arguments are relative to. The start script of an
// AppImage changes to a folder of its own.
func LaunchFolder() string {
	if folder := os.Getenv("OWD"); folder != "" && os.Getenv("APPIMAGE") != "" {
		return folder
	}
	folder, _ := os.Getwd()
	return folder
}
