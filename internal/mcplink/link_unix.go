//go:build !windows

package mcplink

import (
	"errors"
	"net"
	"os"
	"path/filepath"

	"lownotes/internal/local"
)

// endpoint is beside the settings, which the bridge reads anyway. The runtime
// folder would be another one for the bridge: AI apps start it with few
// variables, and XDG_RUNTIME_DIR is not among them.
func endpoint() string { return filepath.Join(local.ConfigDir(), "mcp", "sock") }

// Listen makes a socket in a folder that only this user can enter, so whoever
// serves it runs as this user.
func Listen() (net.Listener, error) {
	socket := endpoint()
	folder := filepath.Dir(socket)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		return nil, err
	}
	// One LowNotes runs for each settings folder: a socket here is a leftover.
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	return listener, nil
}

// Hang ends a connection at once.
func Hang(conn net.Conn) { _ = conn.Close() }

func dial() (net.Conn, error) { return net.Dial("unix", endpoint()) }
