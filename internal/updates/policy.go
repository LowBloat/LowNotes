package updates

import "slices"

// Channel is how LowNotes was installed.
type Channel string

const (
	Internal     Channel = "internal" // Windows and macOS
	AppImage     Channel = "appimage"
	Arch         Channel = "arch"
	Deb          Channel = "deb"
	Rpm          Channel = "rpm"
	Flatpak      Channel = "flatpak"
	Snap         Channel = "snap"
	Portable     Channel = "portable"
	LinuxPackage Channel = "linux_package"
)

// format is the name of the Linux downloads for a channel.
func (c Channel) format() string {
	if slices.Contains([]Channel{AppImage, Arch, Deb, Rpm, Portable}, c) {
		return string(c)
	}
	return ""
}

// Policy says whether LowNotes installs its updates by itself.
type Policy struct {
	Channel    Channel `json:"channel"`
	CanInstall bool    `json:"can_install"`
	// Target is the package in latest.json; nil is the one of the system.
	Target *string `json:"updater_target"`
}

// newPolicy: only an AppImage that can be replaced, and a .deb or .rpm that dpkg
// or rpm really owns and that was built as such, install their updates. The user
// is told of a new version for the others.
func newPolicy(channel Channel, installable bool) Policy {
	policy := Policy{Channel: channel, CanInstall: channel == Internal}
	if installable && slices.Contains([]Channel{AppImage, Deb, Rpm}, channel) {
		target := "linux-" + arch() + "-" + string(channel)
		policy.CanInstall, policy.Target = true, &target
	}
	return policy
}

// linuxInstallation is what was found, apart from finding it, for the tests.
type linuxInstallation struct {
	flatpak, snap bool
	owner         Channel // the package manager that owns the program, if any
	built         string  // see Package
	appImage      bool
	systemPath    bool
}

// channel puts the package manager before an AppImage that a package has inside.
func (i linuxInstallation) channel() Channel {
	switch {
	case i.flatpak:
		return Flatpak
	case i.snap:
		return Snap
	case i.owner != "":
		return i.owner
	case i.built == string(Deb), i.built == string(Rpm), i.built == string(AppImage):
		return Channel(i.built)
	case i.appImage:
		return AppImage
	case i.systemPath:
		return LinuxPackage
	}
	return Portable
}

// ownPackage is false for a program copied out of its package.
func (i linuxInstallation) ownPackage() bool {
	return (i.owner == Deb || i.owner == Rpm) && i.built == string(i.owner)
}
