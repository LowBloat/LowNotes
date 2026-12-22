//go:build !windows

package mcplink

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"lownotes/internal/local"
)

// endpoint is beside the settings, which the bridge reads anyway. The runtime
// folder would be another one for the bridge: AI apps start it with few
// variables, and XDG_RUNTIME_DIR is not among them.
//
// The address of a socket has little room, on macOS 103 bytes. A longer one goes
// to a folder of this user in /tmp instead, named after the settings folder.
func endpoint() string {
	socket := filepath.Join(local.ConfigDir(), "mcp", "sock")
	if len(socket) <= maxAddress {
		return socket
	}
	name := sha256.Sum256([]byte(socket))
	return fmt.Sprintf("/tmp/lownotes-%d-%x/sock", os.Getuid(), name[:8])
}

const maxAddress = 100

// checkFolder makes sure that no other user made the folder or can enter it.
func checkFolder(folder string) error {
	info, err := os.Lstat(folder)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("the folder of the MCP socket belongs to another user or is open to others")
	}
	return nil
}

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
	if err := checkFolder(folder); err != nil {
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

// dial sends nothing yet: the token goes only to a socket of this user.
func dial() (net.Conn, error) {
	socket := endpoint()
	if err := checkFolder(filepath.Dir(socket)); err != nil {
		return nil, err
	}
	return net.Dial("unix", socket)
}
