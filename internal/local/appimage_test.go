package local

import (
	"slices"
	"testing"
)

func TestTheSystemDoesNotGetTheLibrariesOfAnAppImage(t *testing.T) {
	given := []string{
		"HOME=/home/ana", "PATH=/tmp/.mount_x/usr/bin:/usr/bin", "LD_LIBRARY_PATH=/tmp/.mount_x/usr/lib:/tmp/.mount_x/usr/lib64",
		"XDG_DATA_DIRS=/tmp/.mount_x/usr/share:/usr/share", "APPDIR=/tmp/.mount_x", "EMPTY=", "OTHER=/tmp/.mount_xy/lib", "URL=http://a/?b=c",
	}
	want := []string{"HOME=/home/ana", "PATH=/usr/bin", "XDG_DATA_DIRS=/usr/share", "EMPTY=", "OTHER=/tmp/.mount_xy/lib", "URL=http://a/?b=c"}
	if got := withoutAppDir(given, "/tmp/.mount_x"); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if got := withoutAppDir(given, ""); !slices.Equal(got, given) {
		t.Errorf("outside an AppImage: %q", got)
	}
}

func TestArgumentsAreRelativeToTheFolderOfTheUser(t *testing.T) {
	here := t.TempDir()
	t.Chdir(here)
	t.Setenv("OWD", "/home/ana")
	t.Setenv("APPIMAGE", "")
	if got := LaunchFolder(); got != here {
		t.Errorf("%s, not %s", got, here)
	}
	t.Setenv("APPIMAGE", "/home/ana/LowNotes.AppImage")
	if got := LaunchFolder(); got != "/home/ana" {
		t.Error(got)
	}
}
