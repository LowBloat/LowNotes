// Package mcplink connects AI apps to the LowNotes that is running. An AI app
// starts lownotes-mcp, which passes JSON-RPC lines between it and LowNotes
// through a pipe or socket that only this user can open. First it presents the
// token that LowNotes keeps in the credential store, so no AI app has it in its
// configuration. Port of mcp_bridge.rs and of the transport in mcp.rs.
package mcplink

import (
	"bufio"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"lownotes/internal/local"
)

const (
	// TokenSlot names the token among the secrets of the settings.
	TokenSlot = "mcp:token"

	hello             = "LOWNOTES-MCP/1 "
	maxHello          = 256
	maxReply          = 64
	helloTimeout      = 5 * time.Second
	replyTimeout      = 10 * time.Second
	firstRequestLimit = 30 * time.Second
	maxFirstRequest   = 1 << 20
)

// refusal is why LowNotes cannot be reached, for the user of the AI app.
type refusal string

func (r refusal) Error() string { return string(r) }

const (
	notEnabled    = refusal("The LowNotes MCP server is off. Turn it on in LowNotes: Settings > MCP server.")
	notRunning    = refusal("LowNotes is not open. Start LowNotes (it can stay in the tray) and reconnect.")
	otherUser     = refusal("Refused to connect: the LowNotes MCP endpoint belongs to another user's process.")
	denied        = refusal("LowNotes refused the token. If it was regenerated in LowNotes, reconnect the MCP client.")
	noCredentials = refusal("Could not read the MCP token from the system credential store.")
	busy          = refusal("LowNotes is serving too many MCP clients. Try again later.")
)

// Answers of LowNotes to a bridge.
const (
	Accepted = "OK"
	Denied   = "DENIED"
	Busy     = "BUSY"
)

// Reply sends one of them.
func Reply(conn net.Conn, answer string) error {
	_ = conn.SetWriteDeadline(time.Now().Add(helloTimeout))
	_, err := io.WriteString(conn, answer+"\n")
	return errors.Join(err, conn.SetWriteDeadline(time.Time{}))
}

// Authenticate reads what a bridge says first and compares its token.
func Authenticate(conn net.Conn, token string) bool {
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
	line, err := readLine(conn, maxHello)
	presented, ok := strings.CutPrefix(line, hello)
	return err == nil && ok && token != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1 &&
		conn.SetReadDeadline(time.Time{}) == nil
}

// readLine reads byte by byte, so that nothing after the line is consumed.
func readLine(from io.Reader, limit int) (string, error) {
	var line []byte
	for next := make([]byte, 1); ; {
		if _, err := io.ReadFull(from, next); err != nil {
			return "", err
		}
		if next[0] == '\n' {
			return strings.TrimSuffix(string(line), "\r"), nil
		}
		if len(line) == limit {
			return "", errors.New("the line is too long")
		}
		line = append(line, next[0])
	}
}

// Token finds the token through the settings, which belong to the app: nothing
// is changed. It is empty while MCP is off or has never been on.
func Token(secret func(reference string) (string, error)) (string, error) {
	var saved struct {
		Refs map[string]string `json:"credential_refs"`
		Mcp  struct {
			Enabled bool `json:"enabled"`
		} `json:"mcp"`
	}
	file := local.SettingsFile()
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		if data, backupErr := os.ReadFile(local.BackupPath(file)); backupErr == nil {
			err = json.Unmarshal(data, &saved)
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return "", nil // LowNotes was never opened
	}
	reference := saved.Refs[TokenSlot]
	if err != nil || !saved.Mcp.Enabled || !strings.HasPrefix(reference, "v1-") {
		return "", err
	}
	return secret(reference)
}

// Run passes lines between an AI app and LowNotes until one of them closes, and
// returns the exit code. When LowNotes cannot be reached, the first request of
// the AI app is answered with the reason.
func Run(token string, tokenError error, in io.Reader, out io.Writer) int {
	conn, err := open(token, tokenError)
	if err != nil {
		slog.Error(err.Error())
		refuse(err.Error(), in, out)
		return 1
	}
	defer conn.Close()
	ended := make(chan int, 2)
	go func() {
		if _, err := io.Copy(conn, in); err != nil {
			slog.Error("passing on what the AI app says failed", "error", err)
			ended <- 1
			return
		}
		ended <- 0
	}()
	go func() {
		_, err := io.Copy(out, conn)
		slog.Error("LowNotes closed the MCP connection", "error", err)
		ended <- 1
	}()
	return <-ended
}

func open(token string, tokenError error) (net.Conn, error) {
	switch {
	case tokenError != nil:
		slog.Warn("could not read the MCP token", "error", tokenError)
		return nil, noCredentials
	case token == "":
		return nil, notEnabled
	}
	conn, err := dial()
	if err != nil {
		if reason, ok := errors.AsType[refusal](err); ok {
			return nil, reason
		}
		slog.Info("could not open the MCP endpoint", "error", err)
		return nil, notRunning
	}
	_ = conn.SetDeadline(time.Now().Add(replyTimeout))
	_, err = io.WriteString(conn, hello+token+"\n")
	answer, readErr := readLine(conn, maxReply)
	reason := notRunning
	switch err = cmp.Or(err, readErr, conn.SetDeadline(time.Time{})); {
	case err != nil:
		slog.Warn("LowNotes did not answer", "error", err)
	case answer == Accepted:
		return conn, nil
	case answer == Denied:
		reason = denied
	case answer == Busy:
		reason = busy
	}
	conn.Close()
	return nil, reason
}

// refuse answers the first request; notifications have no answer.
func refuse(reason string, in io.Reader, out io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), firstRequestLimit)
	go func() {
		defer cancel()
		lines := bufio.NewScanner(in)
		lines.Buffer(nil, maxFirstRequest)
		for lines.Scan() {
			var request struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(lines.Bytes(), &request) != nil || request.Method == "" || len(request.ID) == 0 || string(request.ID) == "null" {
				continue
			}
			_ = json.NewEncoder(out).Encode(map[string]any{
				"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32000, "message": reason},
			})
			return
		}
	}()
	<-ctx.Done()
}
