package updates

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheInstallerKeepsTheFolderOfAnInstalledCopy(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "Low Notes")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, "LowNotes.exe")
	if got := installerArguments(program); got != "/UPDATE" {
		t.Errorf("a portable copy: %s", got)
	}
	if err := os.WriteFile(filepath.Join(folder, "uninstall.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := installerArguments(program); got != "/UPDATE /D="+folder {
		t.Error(got)
	}
}
