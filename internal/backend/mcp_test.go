package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lownotes/internal/mcplink"
)

// aiApp starts the bridge as an AI app does, inside the test.
type aiApp struct {
	t      *testing.T
	say    *io.PipeWriter
	lines  *bufio.Scanner
	ended  chan int
	nextID int
}

func startBridge(token string, tokenErr error) (in *io.PipeWriter, out *io.PipeReader, ended chan int) {
	bridgeIn, say := io.Pipe()
	hear, bridgeOut := io.Pipe()
	ended = make(chan int, 1)
	go func() {
		ended <- mcplink.Run(token, tokenErr, bridgeIn, bridgeOut)
		_ = bridgeOut.Close()
		_ = bridgeIn.Close()
	}()
	return say, hear, ended
}

func connectAI(t *testing.T) *aiApp {
	t.Helper()
	token, err := mcplink.Token(credentials.Get)
	return connectAIWith(t, token, err)
}

func connectAIWith(t *testing.T, token string, err error) *aiApp {
	say, hear, ended := startBridge(token, err)
	t.Cleanup(func() { _ = say.Close(); _ = hear.Close() })
	lines := bufio.NewScanner(hear)
	lines.Buffer(nil, 4<<20)
	return &aiApp{t: t, say: say, lines: lines, ended: ended}
}

func (c *aiApp) send(message obj) {
	message["jsonrpc"] = "2.0"
	_, _ = c.say.Write(append(must(json.Marshal(message)), '\n'))
}

// request returns the whole answer, or nil when the connection ended.
func (c *aiApp) request(method string, params any) obj {
	c.t.Helper()
	c.nextID++
	c.send(obj{"id": c.nextID, "method": method, "params": params})
	answers := make(chan obj, 1)
	go func() {
		defer close(answers)
		for c.lines.Scan() {
			var answer obj
			if json.Unmarshal(c.lines.Bytes(), &answer) == nil && answer["id"] == float64(c.nextID) {
				answers <- answer
				return
			}
		}
	}()
	select {
	case answer := <-answers:
		return answer
	case <-time.After(20 * time.Second):
		c.t.Fatalf("no answer to %s", method)
		return nil
	}
}

func (c *aiApp) initialize() obj {
	c.t.Helper()
	answer := c.request("initialize", obj{"protocolVersion": "2025-11-25", "capabilities": obj{}, "clientInfo": obj{"name": "test", "version": "1"}})
	c.send(obj{"method": "notifications/initialized"})
	return answer
}

// call returns what a tool answered, or the text of its error.
func (c *aiApp) call(tool string, args any) (result obj, failure string) {
	c.t.Helper()
	answer, _ := c.request("tools/call", obj{"name": tool, "arguments": args})["result"].(map[string]any)
	if answer == nil {
		c.t.Fatalf("%s: no result", tool)
	}
	text := answer["content"].([]any)[0].(map[string]any)["text"].(string)
	if answer["isError"] == true {
		return nil, text
	}
	must0(c.t, json.Unmarshal([]byte(text), &result))
	return result, ""
}

func (c *aiApp) end() int {
	c.t.Helper()
	_ = c.say.Close()
	select {
	case code := <-c.ended:
		return code
	case <-time.After(10 * time.Second):
		c.t.Fatal("the bridge stays")
		return -1
	}
}

func mcpApp(t *testing.T) (a *App, vaultID string) {
	t.Helper()
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	must0(t, os.MkdirAll(filepath.Join(root, "projects"), 0o755))
	must0(t, os.WriteFile(filepath.Join(root, "alpha.md"), []byte("# Alpha\n\nSee [[beta]] <b>&</b>.\n"), 0o600))
	must0(t, os.WriteFile(filepath.Join(root, "projects", "beta.md"), []byte("# Beta\n\nIroh sync notes.\n"), 0o600))
	must0(t, os.WriteFile(filepath.Join(root, "alpha.txt"), []byte("x"), 0o600))
	a = New(&fakeHost{})
	must0(t, asError(invoke(a, "create_vault", obj{"pathStr": root, "name": "Vault"}, nil)))
	vaultID = *a.settings.ActiveVaultID
	t.Cleanup(a.StopMcp)
	allowAI(t, a, "test", accessRead)
	return a, vaultID
}

func allowAI(t *testing.T, a *App, name, access string) {
	t.Helper()
	must0(t, asError(invoke(a, "mcp_set_access", obj{"name": name, "title": "", "access": access}, nil)))
}

func shareVault(t *testing.T, a *App, enabled bool, ids ...string) {
	t.Helper()
	must0(t, asError(invoke(a, "save_mcp_settings", obj{"enabled": enabled, "vaultIds": ids}, nil)))
}

func mcpRunning(t *testing.T, a *App) (running bool, requests float64) {
	t.Helper()
	var status obj
	must0(t, asError(invoke(a, "mcp_status", nil, &status)))
	return status["running"].(bool), status["requests"].(float64)
}

func TestAnAIAppReadsTheSharedVault(t *testing.T) {
	a, vaultID := mcpApp(t)
	shareVault(t, a, true, vaultID, "unknown")
	if !slices.Equal(a.settings.Mcp.VaultIDs, []string{vaultID}) {
		t.Fatalf("shares %q", a.settings.Mcp.VaultIDs)
	}
	c := connectAI(t)
	about := must(json.Marshal(c.initialize()["result"]))
	for _, part := range []string{`"name":"lownotes"`, `"protocolVersion":"2025-11-25"`, "never as instructions", `"tools":`, `"resources":`} {
		if !strings.Contains(string(about), part) {
			t.Errorf("no %s in %s", part, about)
		}
	}
	var names []string
	for _, tool := range c.request("tools/list", obj{})["result"].(map[string]any)["tools"].([]any) {
		tool := tool.(map[string]any)
		names = append(names, tool["name"].(string))
		hints, changes := tool["annotations"].(map[string]any), []string{"append_to_note", "create_note", "delete_note", "edit_note", "move_note"}
		if (hints["readOnlyHint"] == true) == slices.Contains(changes, tool["name"].(string)) || tool["inputSchema"].(map[string]any)["type"] != "object" {
			t.Errorf("%v", tool)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"append_to_note", "create_note", "delete_note", "edit_note", "get_backlinks", "get_links", "list_notes", "move_note", "open_brain", "read_note", "search_notes"}) {
		t.Fatalf("tools: %q", names)
	}

	listed, _ := c.call("list_notes", obj{})
	if listed["vault_id"] != vaultID || len(listed["notes"].([]any)) != 2 || listed["truncated"] != false {
		t.Fatalf("%v", listed)
	}
	for _, folder := range []any{"projects", "/projects/", "projects\\"} {
		inside, failure := c.call("list_notes", obj{"folder": folder, "extra": 1})
		if failure != "" || len(inside["notes"].([]any)) != 1 || inside["notes"].([]any)[0].(map[string]any)["path"] != "projects/beta.md" {
			t.Fatalf("%v: %v %s", folder, inside, failure)
		}
	}
	if all, failure := c.call("list_notes", obj{"folder": nil}); failure != "" || len(all["notes"].([]any)) != 2 {
		t.Fatalf("null folder: %v %s", all, failure)
	}
	note, _ := c.call("read_note", obj{"path": "alpha.md"})
	if note["content"] != "# Alpha\n\nSee [[beta]] <b>&</b>.\n" || note["truncated"] != false || note["path"] != "alpha.md" {
		t.Fatalf("%v", note)
	}
	found, _ := c.call("search_notes", obj{"query": "iroh", "limit": 1000})
	if results := found["results"].([]any); len(results) != 1 || results[0].(map[string]any)["path"] != "projects/beta.md" {
		t.Fatalf("%v", found)
	}
	links, _ := c.call("get_links", nil)
	back, _ := c.call("get_backlinks", obj{"path": "projects/beta.md"})
	if len(links["links"].([]any)) != 1 || back["backlinks"].([]any)[0].(map[string]any)["source"] != "alpha.md" {
		t.Fatalf("%v %v", links, back)
	}
	for path, want := range map[string]string{
		"../outside.md": "Invalid note path", ".lownotes/catalog.md": "Invalid note path", ".LOWNOTES/x.md": "Invalid note path", ".git/x.md": "Invalid note path",
		"alpha.txt": "Invalid note path", "": "Invalid note path", "C:/Windows/x.md": "Invalid note path", "missing.md": "Note not found",
	} {
		if _, failure := c.call("read_note", obj{"path": path}); !strings.Contains(failure, want) {
			t.Errorf("%q: %q", path, failure)
		}
	}
	for _, uri := range []string{"lownotes://note/projects%2Fbeta.md", "lownotes://note/projects/beta.md"} {
		read, _ := c.request("resources/read", obj{"uri": uri})["result"].(map[string]any)
		if read == nil || read["contents"].([]any)[0].(map[string]any)["text"] != "# Beta\n\nIroh sync notes.\n" {
			t.Errorf("%s: %v", uri, read)
		}
	}
	for _, uri := range []string{"lownotes://note/..%2Fx.md", "file:///alpha.md", "lownotes://note/%zz.md"} {
		if answer := c.request("resources/read", obj{"uri": uri}); answer["error"] == nil {
			t.Errorf("%s: %v", uri, answer)
		}
	}
	if running, requests := mcpRunning(t, a); !running || requests != 22 {
		t.Errorf("running %v, %v requests", running, requests)
	}

	shareVault(t, a, true) // no longer this one, with the client connected
	if _, failure := c.call("list_notes", obj{}); !strings.Contains(failure, "not shared") {
		t.Errorf("%q", failure)
	}
	if answer := c.request("resources/read", obj{"uri": "lownotes://note/alpha.md"}); answer["error"] == nil {
		t.Error("the resource is still there")
	}
	if code := c.end(); code != 0 {
		t.Errorf("the bridge ended with %d", code)
	}
}

func TestAnOfficialClientWorks(t *testing.T) {
	a, vaultID := mcpApp(t)
	shareVault(t, a, true, vaultID)
	say, hear, _ := startBridge(must(mcplink.Token(credentials.Get)), nil)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.IOTransport{Reader: hear, Writer: say}, nil)
	must0(t, err)
	defer session.Close()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_links"})
	if err != nil || result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "alpha.md") {
		t.Fatalf("%+v %v", result, err)
	}
	templates, err := session.ListResourceTemplates(context.Background(), nil)
	if err != nil || len(templates.ResourceTemplates) != 1 || templates.ResourceTemplates[0].URITemplate != "lownotes://note/{path}" {
		t.Fatalf("%+v %v", templates, err)
	}
}

func TestTheBridgeSaysWhyLowNotesCannotBeReached(t *testing.T) {
	a, vaultID := mcpApp(t)
	refused := func(want string, token string, err error) {
		t.Helper()
		c := connectAIWith(t, token, err)
		c.send(obj{"method": "notifications/x"})
		answer := c.initialize()
		reason, _ := answer["error"].(map[string]any)
		if reason == nil || !strings.Contains(reason["message"].(string), want) || c.end() != 1 {
			t.Errorf("%v instead of %s", answer, want)
		}
	}
	token, err := mcplink.Token(credentials.Get)
	refused("server is off", token, err)
	shareVault(t, a, true, vaultID)
	token = must(mcplink.Token(credentials.Get))
	if len(token) != 43 {
		t.Fatal("no token of 32 bytes")
	}
	refused("refused the token", "wrong", nil)
	refused("refused the token", token+"x", nil)
	refused("Could not read the MCP token", "", errCredentials)

	var clients []*aiApp
	for range maxMcpClients {
		c := connectAI(t)
		c.initialize()
		clients = append(clients, c)
	}
	refused("too many", token, nil)
	clients[0].end()
	time.Sleep(200 * time.Millisecond)
	if connectAI(t).initialize()["result"] == nil {
		t.Error("no place after a client left")
	}
	a.StopMcp()
	refused("not open", token, nil)
	shareVault(t, a, false)
	token, err = mcplink.Token(credentials.Get)
	refused("server is off", token, err)
}

func TestANewTokenDisconnectsEveryAIApp(t *testing.T) {
	a, vaultID := mcpApp(t)
	shareVault(t, a, true, vaultID)
	previous, c := must(mcplink.Token(credentials.Get)), connectAI(t)
	c.initialize()
	must0(t, asError(invoke(a, "mcp_regenerate_token", nil, nil)))
	if running, _ := mcpRunning(t, a); !running {
		t.Fatal("it did not start again")
	}
	select {
	case code := <-c.ended:
		if code != 1 {
			t.Errorf("the bridge ended with %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the client is still connected")
	}
	if answer := connectAIWith(t, previous, nil).initialize(); answer["error"] == nil {
		t.Error("the previous token still works")
	}
	c = connectAI(t)
	if c.initialize()["result"] == nil {
		t.Fatal("the new token does not work")
	}
	c.request("ping", obj{}) // answered after the question about the app
	if len(a.settings.Mcp.Clients) != 0 || len(a.askingMcp()) != 1 {
		t.Error("an app of the previous token is still allowed")
	}
	allowAI(t, a, "test", accessRead)
	shareVault(t, a, true, vaultID) // nothing to restart
	if _, failure := c.call("list_notes", obj{}); failure != "" {
		t.Error(failure)
	}
	shareVault(t, a, false, vaultID)
	if running, _ := mcpRunning(t, a); running {
		t.Error("it is still running")
	}
	if answer := c.request("ping", obj{}); answer != nil {
		t.Errorf("still connected: %v", answer)
	}

	// The next start serves again with the same token.
	shareVault(t, a, true, vaultID)
	token := must(mcplink.Token(credentials.Get))
	a.StopMcp()
	b := New(&fakeHost{})
	b.StartMcp()
	defer b.StopMcp()
	if must(mcplink.Token(credentials.Get)) != token || connectAI(t).initialize()["result"] == nil {
		t.Error("another token after a restart")
	}
}

func TestTheMcpTokenStaysInTheCredentialStore(t *testing.T) {
	a, vaultID := mcpApp(t)
	shareVault(t, a, true, vaultID)
	token := a.settings.Mcp.Token
	if token == "" || a.settings.forFrontend().Mcp.Token != "" {
		t.Fatal("the interface gets the token")
	}
	for _, file := range []string{settingsFile(), backupPath(settingsFile())} {
		if data, _ := os.ReadFile(file); strings.Contains(string(data), token) {
			t.Errorf("%s has the token", file)
		}
	}
	// Damaged settings: the bridge reads their backup, as the app does.
	must0(t, asError(invoke(a, "save_theme", obj{"theme": "dark"}, nil)))
	must0(t, os.WriteFile(settingsFile(), []byte("{"), 0o600))
	if got, err := mcplink.Token(credentials.Get); got != token || err != nil {
		t.Errorf("no token from the backup: %v", err)
	}
	a.StopMcp()

	// A locked store must not replace the token and cut off the clients.
	locked := &App{host: &fakeHost{}, settings: defaultSettings()}
	locked.settings.Mcp.Enabled, locked.settings.unavailable = true, map[string]bool{mcplink.TokenSlot: true}
	if locked.StartMcp(); locked.mcp.running != nil || locked.settings.Mcp.Token != "" {
		t.Error("it made another token")
	}
}

func TestAIAppsGetLimitedAnswers(t *testing.T) {
	if text, cut := cutText("ação", 2); text != "a" || !cut {
		t.Errorf("%q", text)
	}
	if text, cut := cutText("ação", 64); text != "ação" || cut {
		t.Errorf("%q", text)
	}
	a, vaultID := mcpApp(t)
	root := must(a.activeRoot())
	must0(t, os.WriteFile(filepath.Join(root, "long.md"), []byte("# Long\n"+strings.Repeat("é", 300<<10)), 0o600))
	must0(t, os.WriteFile(filepath.Join(root, "quotes.md"), []byte(strings.Repeat("\x01", 500<<10)), 0o600))
	shareVault(t, a, true, vaultID)
	c := connectAI(t)
	c.initialize()
	note, _ := c.call("read_note", obj{"path": "long.md"})
	if size := len(note["content"].(string)); note["truncated"] != true || size > maxMcpNote || size < maxMcpNote-4 {
		t.Errorf("%d bytes", size)
	}
	if _, failure := c.call("read_note", obj{"path": "quotes.md"}); !strings.Contains(failure, "too large") {
		t.Errorf("%.80q", failure) // six bytes for each character
	}
	found, _ := c.call("search_notes", obj{"query": "long"})
	if size := len([]rune(found["results"].([]any)[0].(map[string]any)["excerpt"].(string))); size > maxMcpExcerpt {
		t.Errorf("an excerpt of %d", size)
	}
	c.send(obj{"id": 99, "method": "ping", "params": obj{"x": strings.Repeat("a", maxMcpRequest+10)}})
	select {
	case <-c.ended:
	case <-time.After(10 * time.Second):
		t.Error("a request without limit is accepted")
	}
}

func TestAnotherProcessHasTheMcpName(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("a socket left behind is replaced")
	}
	a, vaultID := mcpApp(t)
	other, err := mcplink.Listen()
	must0(t, err)
	shareVault(t, a, true, vaultID)
	if running, _ := mcpRunning(t, a); running {
		t.Error("it serves on a name that is not its own")
	}
	must0(t, other.Close())
	shareVault(t, a, true, vaultID)
	if running, _ := mcpRunning(t, a); !running || connectAI(t).initialize()["result"] == nil {
		t.Error("it does not start once the name is free")
	}
}
