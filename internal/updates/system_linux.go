package updates

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"lownotes/internal/local"
)

func running() string {
	if image := os.Getenv("APPIMAGE"); image != "" {
		return image
	}
	program, _ := os.Executable()
	return program
}

// Detect asks the package managers who owns the program, whatever the
// distribution is: a portable copy on Arch is not a package of pacman.
func Detect() Policy {
	program := running()
	_, noFlatpak := os.Stat("/.flatpak-info")
	found := linuxInstallation{
		flatpak: os.Getenv("FLATPAK_ID") != "" || noFlatpak == nil, snap: os.Getenv("SNAP") != "",
		built: Package, appImage: os.Getenv("APPIMAGE") != "",
	}
	for _, folder := range []string{"/usr/", "/opt/", "/nix/", "/app/", "/snap/", "/var/lib/flatpak/"} {
		found.systemPath = found.systemPath || strings.HasPrefix(program, folder)
	}
	if !found.flatpak && !found.snap && program != "" {
		for _, manager := range []struct {
			channel       Channel
			program, flag string
		}{{Arch, "pacman", "-Qoq"}, {Deb, "dpkg-query", "-S"}, {Rpm, "rpm", "-qf"}} {
			query := exec.Command(manager.program, manager.flag, program)
			query.Env = local.SystemEnvironment()
			if query.Run() == nil {
				found.owner = manager.channel
				break
			}
		}
	}
	channel := found.channel()
	installable := found.ownPackage()
	if channel == AppImage {
		probe, err := os.CreateTemp(filepath.Dir(program), ".lownotes-update-check-*")
		if installable = err == nil; installable {
			_ = probe.Close()
			_ = os.Remove(probe.Name())
		}
	}
	return newPolicy(channel, installable)
}

func install(_ string, data []byte) (leave bool, err error) {
	switch Channel(Package) {
	case Deb:
		return false, installPackage(data, "!<arch>\ndebian-binary", "package.deb", "dpkg", "-i")
	case Rpm:
		return false, installPackage(data, "\xed\xab\xee\xdb", "package.rpm", "rpm", "-U")
	}
	return false, replaceFile(running(), data)
}

// installPackage asks for the password of an administrator in the window of the
// system. LowNotes never asks for it, unlike v0.5 where polkit is missing.
func installPackage(data []byte, magic, name, program, flag string) error {
	if !bytes.HasPrefix(data, []byte(magic)) {
		return errors.New("the update is not a package of this system")
	}
	file, err := savePackage(name, data)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(file))
	if output, err := exec.Command("pkexec", program, flag, file).CombinedOutput(); err != nil {
		return fmt.Errorf("%s did not install the update: %w %s", program, err, bytes.TrimSpace(output))
	}
	return nil
}
