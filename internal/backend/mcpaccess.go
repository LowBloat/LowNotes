package backend

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Each AI app needs the permission of the user, who gives it in the window of
// LowNotes when the app connects for the first time. An app is known by the name
// it says it has: this keeps apps apart for the user, and is no protection from
// a program that lies about its name, which could read the files anyway.

const (
	accessDenied = "denied"
	accessRead   = "read"
	accessBrain  = "brain" // and change the notes inside brainFolder
	accessAll    = "all"

	maxMcpKnown  = 100
	maxMcpAsking = 8

	errMcpDenied      = cmdError("mcp.denied")
	errMcpNotAnswered = cmdError("mcp.notAnswered")
)

// How long a request waits for the user. AI apps give up after a minute.
var mcpAnswerWait = 45 * time.Second

// McpClient is an AI app that the user allowed or refused.
type McpClient struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Access string `json:"access"`
}

// mcpAsking has the AI apps that wait for the user.
type mcpAsking struct {
	mu   sync.Mutex
	list []*mcpQuestion
}

type mcpQuestion struct {
	McpClient
	raised   bool // the window came to the front for it
	answered chan struct{}
}

func mcpClientOf(session *mcp.ServerSession) McpClient {
	params := session.InitializeParams()
	if params == nil || params.ClientInfo == nil {
		return McpClient{}
	}
	return McpClient{Name: shownName(params.ClientInfo.Name), Title: shownName(params.ClientInfo.Title)}
}

// shownName is safe to show: in one line, short, and without characters that
// change how the text around them reads.
func shownName(name string) string {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)
	runes := []rune(strings.TrimSpace(name))
	return string(runes[:min(60, len(runes))])
}

func (a *App) knownMcpClient(name string) (access string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, client := range a.settings.Mcp.Clients {
		if client.Name == name {
			return client.Access
		}
	}
	return ""
}

func (a *App) askingMcp() []McpClient {
	a.mcp.asking.mu.Lock()
	defer a.mcp.asking.mu.Unlock()
	list := []McpClient{}
	for _, question := range a.mcp.asking.list {
		list = append(list, question.McpClient)
	}
	return list
}

func (a *App) showAskingMcp() { a.host.Emit("mcp:asking", a.askingMcp()) }

// askAbout puts an app nobody decided about before the user.
func (a *App) askAbout(client McpClient) *mcpQuestion {
	asking := &a.mcp.asking
	asking.mu.Lock()
	for _, question := range asking.list {
		if question.Name == client.Name {
			asking.mu.Unlock()
			return question
		}
	}
	if len(asking.list) >= maxMcpAsking {
		asking.mu.Unlock()
		return nil
	}
	question := &mcpQuestion{McpClient: client, answered: make(chan struct{})}
	asking.list = append(asking.list, question)
	asking.mu.Unlock()
	a.showAskingMcp()
	return question
}

// mcpConnected asks as soon as an app connects, without disturbing the user.
func (a *App) mcpConnected(client McpClient) {
	if a.knownMcpClient(client.Name) == "" {
		a.askAbout(client)
	}
}

// mcpAccess is what the user lets an AI app do. The first request waits for the
// answer, with the window in front.
func (a *App) mcpAccess(ctx context.Context, client McpClient) (string, error) {
	access := a.knownMcpClient(client.Name)
	if access == "" {
		question := a.askAbout(client)
		if question == nil {
			return "", errMcpNotAnswered
		}
		a.mcp.asking.mu.Lock()
		raise := !question.raised
		question.raised = true
		a.mcp.asking.mu.Unlock()
		if raise {
			a.host.ShowWindow()
		}
		wait := time.NewTimer(mcpAnswerWait)
		defer wait.Stop()
		select {
		case <-question.answered:
		case <-wait.C:
		case <-ctx.Done():
		}
		access = a.knownMcpClient(client.Name)
	}
	switch access {
	case accessRead, accessBrain, accessAll:
		return access, nil
	case "":
		return "", errMcpNotAnswered
	}
	return "", errMcpDenied
}

// settleMcp takes away the question about an app, or all of them.
func (a *App) settleMcp(about func(name string) bool) {
	asking := &a.mcp.asking
	asking.mu.Lock()
	before := len(asking.list)
	asking.list = slices.DeleteFunc(asking.list, func(question *mcpQuestion) bool {
		if !about(question.Name) {
			return false
		}
		close(question.answered)
		return true
	})
	changed := len(asking.list) != before
	asking.mu.Unlock()
	if changed {
		a.showAskingMcp()
	}
}

// setMcpAccess keeps what the user decided about an app, also in place of an
// earlier decision. Without access the app is forgotten, and has to ask again.
// vaultID is the vault that the user read about when allowing the app.
func (a *App) setMcpAccess(client McpClient, access string, vaultID *string) error {
	if !slices.Contains([]string{"", accessDenied, accessRead, accessBrain, accessAll}, access) {
		return errMcpDenied
	}
	client.Name, client.Title, client.Access = shownName(client.Name), shownName(client.Title), access
	if access != "" || a.knownMcpClient(client.Name) != "" {
		_, err := a.update(func(s *AppSettings) error {
			clients := slices.Clone(s.Mcp.Clients)
			at := slices.IndexFunc(clients, func(known McpClient) bool { return known.Name == client.Name })
			switch {
			case access == "":
				clients = slices.DeleteFunc(clients, func(known McpClient) bool { return known.Name == client.Name })
			case at >= 0:
				clients[at].Access = access
			default:
				clients = append(clients, client)
				clients = clients[max(0, len(clients)-maxMcpKnown):]
			}
			s.Mcp.Clients = clients
			if vaultID != nil && access != "" && access != accessDenied && !slices.Contains(s.Mcp.VaultIDs, *vaultID) &&
				slices.ContainsFunc(s.Vaults, func(vault VaultConfig) bool { return vault.ID == *vaultID }) {
				s.Mcp.VaultIDs = append(slices.Clone(s.Mcp.VaultIDs), *vaultID)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	a.settleMcp(func(name string) bool { return name == client.Name })
	return nil
}
