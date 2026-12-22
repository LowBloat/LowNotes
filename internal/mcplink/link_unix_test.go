//go:build !windows

package mcplink

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestALongSettingsFolderStillGetsASocket(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 120))
	t.Setenv("LOWNOTES_CONFIG_DIR", long)
	folder := filepath.Dir(endpoint())
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	if len(endpoint()) > maxAddress || strings.HasPrefix(folder, long) {
		t.Fatal(endpoint())
	}
	listener, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()

	// Whoever could enter the folder could have made the socket.
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if conn, err := dial(); err == nil {
		conn.Close()
		t.Error("it trusts a folder that is open to others")
	}
}
