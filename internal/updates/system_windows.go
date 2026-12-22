package updates

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Detect returns how LowNotes was installed.
func Detect() Policy { return newPolicy(Internal, false) }

// install starts the installer, which waits for LowNotes to end.
func install(version string, data []byte) (leave bool, err error) {
	file, err := savePackage("LowNotes-"+version+"-setup.exe", data)
	if err != nil {
		return false, err
	}
	program, err := os.Executable()
	if err != nil {
		return false, err
	}
	// Not exec.Command, which cannot start an installer that asks for elevation.
	err = windows.ShellExecute(0, utf16("open"), utf16(file), utf16(installerArguments(program)), nil, windows.SW_SHOWNORMAL)
	return err == nil, err
}

func utf16(text string) *uint16 {
	pointer, err := windows.UTF16PtrFromString(text)
	if err != nil { // a zero byte: in no path
		panic(err)
	}
	return pointer
}

// installerArguments keeps the folder of an installed copy. A portable one is not
// turned into an installation: that goes to its usual place, as in v0.5.
func installerArguments(program string) string {
	folder := filepath.Dir(program)
	if _, err := os.Stat(filepath.Join(folder, "uninstall.exe")); err != nil {
		return "/UPDATE"
	}
	return "/UPDATE /D=" + folder // NSIS wants it last, and without quotes
}
