package mcplink

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"lownotes/internal/local"
)

// endpoint is one for each user and settings folder: pipe names are of the whole
// computer.
func endpoint(user string) string {
	hash := sha256.Sum256([]byte(user + "\n" + local.ConfigDir()))
	return `\\.\pipe\lownotes-v6-mcp-` + hex.EncodeToString(hash[:8])
}

// Listen fails when another process already has the name. Only this user may
// open the pipe, and only from this computer.
func Listen() (net.Listener, error) {
	user, err := userOf(windows.GetCurrentProcessToken())
	if err != nil {
		return nil, err
	}
	config := &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + user + ")", InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10}
	// The clients of a server that has just stopped may take a moment to leave.
	for wait := 0; ; wait++ {
		listener, err := winio.ListenPipe(endpoint(user), config)
		if err == nil || wait == 20 {
			return listener, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Hang ends a connection at once, also for a client that is not reading. What it
// has not read yet is lost.
func Hang(conn net.Conn) {
	if pipe, ok := conn.(interface{ Disconnect() error }); ok {
		_ = pipe.Disconnect()
	}
	_ = conn.Close()
}

// dial connects only to a process of this user: another one could have taken the
// name first, to be told the token.
func dial() (net.Conn, error) {
	user, err := userOf(windows.GetCurrentProcessToken())
	if err != nil {
		return nil, err
	}
	patience := 2 * time.Second
	conn, err := winio.DialPipe(endpoint(user), &patience)
	if errors.Is(err, winio.ErrTimeout) || errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, busy
	}
	if err != nil {
		return nil, err
	}
	if server, err := serverUser(conn); err != nil || server != user {
		slog.Warn("the MCP endpoint is not of this user", "error", err)
		conn.Close()
		return nil, otherUser
	}
	return conn, nil
}

func serverUser(conn net.Conn) (string, error) {
	pipe, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return "", errors.New("the pipe has no handle")
	}
	var id uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(pipe.Fd()), &id); err != nil {
		return "", err
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, id)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return "", err
	}
	defer token.Close()
	return userOf(token)
}

func userOf(token windows.Token) (string, error) {
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}
