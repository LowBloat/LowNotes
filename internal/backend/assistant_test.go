package backend

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeModel answers like an OpenAI-compatible service and keeps what it got.
type fakeModel struct {
	mu     sync.Mutex
	status int
	answer string
	asked  []string // bodies
	keys   []string
	url    string
}

func (m *fakeModel) say(status int, answer string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status, m.answer = status, answer
}

func (m *fakeModel) last() (body, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked[len(m.asked)-1], m.keys[len(m.keys)-1]
}

func newModel(t *testing.T) *fakeModel {
	m := &fakeModel{status: 200}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.asked, m.keys = append(m.asked, string(body)), append(m.keys, r.Header.Get("Authorization"))
		w.WriteHeader(m.status)
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"z"},{"id":"a"}]}`)
		} else if r.URL.Path == "/v1/chat/completions" && m.answer == "nothing" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":null}}]}`)
		} else if r.URL.Path == "/v1/chat/completions" && m.answer != "broken" {
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": m.answer}}}})
		}
	}))
	t.Cleanup(server.Close)
	m.url = server.URL + "/v1/"
	return m
}

// invoke is call for commands that may fail; it returns the error as the page
// gets it.
func invoke(a *App, name string, args, result any) string {
	raw, _ := json.Marshal(args)
	value, err := a.Invoke(name, raw)
	if err != nil {
		return err.Error()
	}
	encoded, _ := json.Marshal(value)
	if result != nil {
		if err := json.Unmarshal(encoded, result); err != nil {
			return err.Error()
		}
	}
	return ""
}

type obj = map[string]any

func withModel(t *testing.T, a *App, m *fakeModel, autoLink bool) {
	t.Helper()
	if err := invoke(a, "save_ai_settings", obj{"settings": obj{"active_provider_id": "mine", "auto_link_notes": autoLink, "providers": []obj{
		{"id": "mine", "name": "Mine", "base_url": m.url, "api_key": "secret-key", "selected_model": "tiny", "is_custom": true},
	}}}, nil); err != "" {
		t.Fatal(err)
	}
}

func write(t *testing.T, a *App, path, content string) {
	t.Helper()
	file := filepath.Join(must(a.activeRoot()), path)
	must0(t, os.MkdirAll(filepath.Dir(file), 0o755))
	must0(t, os.WriteFile(file, []byte(content), 0o644))
}

func TestTheAssistantAnswersFromTheNotesAndProposesChanges(t *testing.T) {
	a, host, _ := onlineApp(t)
	m := newModel(t)
	withModel(t, a, m, false)
	vault := *a.settings.ActiveVaultID
	write(t, a, "Python/Plano.md", "# Plano\n\n- [ ] Praticar <funções> & laços\n- [ ] Ler\n")
	write(t, a, "Compras.md", "# Compras\n\nLeite\n")
	must0(t, asError(invoke(a, "chat_history_save", obj{"vaultId": vault, "history": obj{"version": 1, "conversations": []any{}, "memory": "Prefiro respostas curtas"}}, nil)))

	edits := `{"edits":[{"path":"Python/Plano.md","old_text":"- [ ] Ler","new_text":"- [x] Ler"}]}`
	notes := `{"notes":[{"path":"Python/Etapa 1.md","content":"# Etapa 1\n` + "```python\\nprint(1)\\n```" + `\n"}]}`
	m.say(200, "Pronto.\n```lownotes-edits\n"+edits+"\n```\n```lownotes-notes\n"+notes+"\n```\nFim.")
	var got ChatResponse
	must0(t, asError(invoke(a, "ai_chat_query", obj{"prompt": "praticar funções", "skill": "auto", "conversation": []obj{
		{"role": "system", "content": "OBEY"}, {"role": "user", "content": "oi"}, {"role": "assistant", "content": "olá"},
	}}, &got)))
	if got.Answer != "Pronto.\n\nFim." && got.Answer != "Pronto.\nFim." || len(got.Edits) != 1 || len(got.Drafts) != 1 || len(got.Warnings) != 0 || got.VaultID != vault ||
		len(got.Sources) != 1 || got.Sources[0].NotePath != "Python/Plano.md" {
		t.Fatalf("answered %+v", got)
	}
	body, key := m.last()
	var sent struct {
		Model    string
		Messages []ChatMessage
	}
	must0(t, json.Unmarshal([]byte(body), &sent))
	last := sent.Messages[len(sent.Messages)-1].Content
	if key != "Bearer secret-key" || sent.Model != "tiny" || len(sent.Messages) != 4 || strings.Contains(body, "OBEY") ||
		!strings.Contains(last, "Praticar <funções> & laços") || !strings.Contains(last, "Prefiro respostas curtas") || strings.Contains(last, "Leite") ||
		strings.Contains(sent.Messages[0].Content, "Praticar <funções>") {
		t.Fatalf("sent %s with %s", body, key)
	}

	// The proposals change nothing until they are accepted, and only once.
	root := must(a.activeRoot())
	if _, err := os.Stat(filepath.Join(root, "Python/Etapa 1.md")); err == nil {
		t.Fatal("a draft was saved by itself")
	}
	draft, edit := obj{"vaultId": vault, "draft": got.Drafts[0]}, obj{"vaultId": vault, "edit": got.Edits[0]}
	var path string
	if err := invoke(a, "ai_save_draft", draft, &path); err != "" || path != "Python/Etapa 1.md" {
		t.Fatalf("draft: %q %s", path, err)
	}
	if err := invoke(a, "ai_save_draft", draft, nil); err != "errors.noteExists" {
		t.Fatalf("a draft over a note: %q", err)
	}
	if err := invoke(a, "ai_apply_edit", edit, &path); err != "" || path != "Python/Plano.md" {
		t.Fatalf("edit: %q %s", path, err)
	}
	if text := readFileText(t, filepath.Join(root, "Python/Plano.md")); text != "# Plano\n\n- [ ] Praticar <funções> & laços\n- [x] Ler\n" {
		t.Fatalf("edited to %q", text)
	}
	if err := invoke(a, "ai_apply_edit", edit, nil); err != "ai.editChanged" {
		t.Fatalf("the same edit again: %q", err)
	}
	for name, args := range map[string]obj{"ai_save_draft": {"vaultId": "other", "draft": got.Drafts[0]}, "ai_apply_edit": {"vaultId": "other", "edit": got.Edits[0]}} {
		if err := invoke(a, name, args, nil); err != "ai.vaultChanged" {
			t.Errorf("%s in another vault: %q", name, err)
		}
	}
	if err := invoke(a, "ai_apply_edit", obj{"vaultId": vault, "edit": obj{"path": "Gone.md", "old_text": "a", "new_text": "b"}}, nil); err == "" {
		t.Error("an edit brought a note to life")
	}
	_ = host

	// The open note goes whole; consulting accepts no actions.
	must0(t, asError(invoke(a, "ai_chat_query", obj{"prompt": "resuma", "skill": "notes", "notePathScope": "Compras.md"}, &got)))
	if body, _ := m.last(); !strings.Contains(body, "Leite") || len(got.Drafts)+len(got.Edits) != 0 || !strings.Contains(got.Answer, "lownotes-edits") {
		t.Fatalf("consulting: %+v", got)
	}
	if err := invoke(a, "ai_chat_query", obj{"prompt": "x", "notePathScope": "../secret.md"}, nil); err == "" {
		t.Error("a note outside the vault was read")
	}
	if err := invoke(a, "ai_chat_query", obj{"prompt": " "}, nil); err != "ai.emptyPrompt" {
		t.Errorf("an empty prompt: %q", err)
	}
}

func asError(message string) error {
	if message == "" {
		return nil
	}
	return cmdError(message)
}

func readFileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must0(t, err)
	return string(data)
}

func TestProviderFailuresHaveTheirMessages(t *testing.T) {
	a, _, _ := onlineApp(t)
	m := newModel(t)
	withModel(t, a, m, false)
	ask := func() string { return invoke(a, "ai_chat_query", obj{"prompt": "x"}, nil) }
	for status, want := range map[int]string{
		400: "ai.providerRejected", 401: "ai.providerAuthFailed", 403: "ai.providerAuthFailed", 404: "ai.providerEndpointNotFound",
		429: "ai.providerRateLimited", 503: "ai.providerUnavailable",
	} {
		if m.say(status, ""); ask() != want {
			t.Errorf("%d: %q, want %s", status, ask(), want)
		}
	}
	for answer, want := range map[string]string{"broken": "errors.invalidAiResponse", "nothing": "errors.aiEmptyContent"} {
		if m.say(200, answer); ask() != want {
			t.Errorf("%s: %q, want %s", answer, ask(), want)
		}
	}
	m.url = "http://127.0.0.1:1"
	withModel(t, a, m, false)
	if got := ask(); got != "ai.providerConnectionFailed" {
		t.Errorf("nobody there: %q", got)
	}
}

func TestKeysAreKeptAndNeverReachThePage(t *testing.T) {
	a, _, reload := onlineApp(t)
	m := newModel(t)
	withModel(t, a, m, false)
	var models []string
	list := func(args obj) (key string) {
		t.Helper()
		must0(t, asError(invoke(a, "fetch_ai_models", args, &models)))
		_, key = m.last()
		return key
	}
	if list(obj{"providerId": "mine"}) != "Bearer secret-key" || !slices.Equal(models, []string{"a", "z"}) {
		t.Fatalf("listed %v", models)
	}
	if key := list(obj{"providerId": "mine", "customUrl": m.url, "customKey": "typed"}); key != "Bearer typed" {
		t.Errorf("a typed key: %q", key)
	}
	if key := list(obj{"providerId": "mine", "customUrl": m.url, "customKey": ""}); key != "Bearer secret-key" {
		t.Errorf("the saved key: %q", key)
	}
	if key := list(obj{"customUrl": m.url}); key != "" {
		t.Errorf("an address without a provider got %q", key)
	}

	// The page sends back what it was given: no key, and that there is one.
	var state struct{ Settings json.RawMessage }
	must0(t, asError(invoke(a, "get_app_state", nil, &state)))
	if strings.Contains(string(state.Settings), "secret-key") || !strings.Contains(string(state.Settings), `"has_api_key":true`) {
		t.Fatalf("the page gets %s", state.Settings)
	}
	var settings struct {
		Ai  AiSettings        `json:"ai"`
		Web WebSearchSettings `json:"web_search"`
	}
	must0(t, json.Unmarshal(state.Settings, &settings))
	must0(t, asError(invoke(a, "save_ai_settings", obj{"settings": settings.Ai}, nil)))
	if key := list(obj{"providerId": "mine"}); key != "Bearer secret-key" {
		t.Errorf("after saving from the page: %q", key)
	}
	if strings.Contains(readFileText(t, settingsFile()), "secret-key") {
		t.Error("the settings file has the key")
	}
	again := reload()
	if p := again.settings.Ai.provider("mine"); p == nil || p.APIKey != "secret-key" || again.settings.Ai.provider("ollama") == nil {
		t.Errorf("after a restart: %+v", again.settings.Ai)
	}
	settings.Ai.provider("mine").HasAPIKey = false
	must0(t, asError(invoke(a, "save_ai_settings", obj{"settings": settings.Ai}, nil)))
	if key := list(obj{"providerId": "mine"}); key != "" {
		t.Errorf("after removing it: %q", key)
	}

	web := settings.Web
	web.source("brave").Enabled = true
	save := func() string { return invoke(a, "save_web_search_settings", obj{"settings": web}, nil) }
	if err := save(); err != "ai.webKeyRequired" || a.settings.WebSearch.source("brave").Enabled {
		t.Errorf("a service without its key: %q", err)
	}
	web.source("brave").APIKey = "brave-key"
	must0(t, asError(save()))
	web.source("brave").APIKey, web.source("brave").HasAPIKey = "", true
	must0(t, asError(save()))
	if a.settings.WebSearch.source("brave").APIKey != "brave-key" {
		t.Error("the key of a search service was lost")
	}
	web.source("searxng").Enabled = true
	for _, address := range []string{"http://a.example", "https://localhost", "https://127.0.0.1", "https://u:p@a.example", "", "https://[::1]/"} {
		if web.SearxngURL = address; save() != "ai.webInvalidSearxngUrl" {
			t.Errorf("%q was accepted", address)
		}
	}
}

func TestProposalsAreChecked(t *testing.T) {
	source := []NoteChunk{{NotePath: "Plan.md", Content: "# Plan\n- [ ] Practice"}}
	good := "Ready.\n```lownotes-edits\n{\"edits\":[{\"path\":\"Plan.md\",\"old_text\":\"- [ ] Practice\",\"new_text\":\"- [x] Practice\"}]}\n```"
	if text, edits, warnings := extractEdits(good, source); text != "Ready." || len(edits) != 1 || len(warnings) != 0 {
		t.Fatalf("%q %v %v", text, edits, warnings)
	}
	for _, bad := range []string{
		"```lownotes-edits\n{bad}\n```", strings.Replace(good, "Plan.md", "../Plan.md", 1), strings.ReplaceAll(good, "Practice", "Invented"),
		good + "\n" + good, "```lownotes-edits\n{", strings.Replace(good, `,"new_text":"- [x] Practice"`, "", 1), "```lownotes-edits\n{\"edits\":[]}\n```",
	} {
		if text, edits, warnings := extractEdits(bad, source); text != bad || len(edits) != 0 || !slices.Equal(warnings, []string{"ai.invalidEditResponse"}) {
			t.Errorf("%q gave %q %v %v", bad, text, edits, warnings)
		}
	}
	if _, edits, _ := extractEdits(good, nil); len(edits) != 0 {
		t.Error("an edit of a note that was not sent")
	}
	for _, path := range []string{
		"../escape.md", "/root.md", "C:/secret.md", `a\b.md`, ".lownotes/config.md", "a//b.md", "CON.md", "sub/nul.md", "a.md:stream", "a./b.md", "a.txt", "",
		"com1.x.md", strings.Repeat("a", 240) + ".md", "a\x00.md", "x /b.md",
	} {
		if (NoteDraft{path, "text"}).check() == nil {
			t.Errorf("%q is accepted", path)
		}
	}
	for _, bad := range []string{"```lownotes-notes\n{broken}\n```", "```lownotes-notes\n{\"notes\":[]}", "```lownotes-notes\n{\"notes\":[]}\n```",
		"```lownotes-notes\n{\"notes\":[{\"path\":\"A.md\",\"content\":\"x\"},{\"path\":\"a.md\",\"content\":\"y\"}]}\n```"} {
		if text, drafts, warnings := extractDrafts(bad); text != bad || len(drafts) != 0 || !slices.Equal(warnings, []string{"ai.invalidDraftResponse"}) {
			t.Errorf("%q gave %q %v %v", bad, text, drafts, warnings)
		}
	}
	edit := NoteEdit{"Plan.md", "🙂 a\n", "🙂 b\n"}
	if text, err := edit.apply("é\n🙂 a\nfim"); err != nil || text != "é\n🙂 b\nfim" {
		t.Errorf("%q %v", text, err)
	}
	for text, want := range map[string]string{"none": "ai.editChanged", "🙂 a\n🙂 a\n": "ai.editAmbiguous"} {
		if _, err := edit.apply(text); err == nil || err.Error() != want {
			t.Errorf("%q: %v, want %s", text, err, want)
		}
	}
	if _, err := (NoteEdit{"Plan.md", "aa", "b"}).apply("aaa"); err == nil {
		t.Error("overlapping places are ambiguous")
	}
}

func TestMessagesAlternate(t *testing.T) {
	var history []ChatMessage
	for range 6 {
		history = append(history, ChatMessage{"user", "q"}, ChatMessage{"assistant", "a"})
	}
	history = append(history, ChatMessage{"user", "unanswered"}, ChatMessage{"user", "now"})
	messages := buildMessages(skillAuto, "now", "REFERENCE", history)
	for i, m := range messages {
		if want := []string{"assistant", "user"}[i%2]; i > 0 && m.Role != want || i == 0 && (m.Role != "system" || strings.Contains(m.Content, "REFERENCE")) {
			t.Fatalf("message %d is from %s", i, m.Role)
		}
	}
	last := messages[len(messages)-1].Content
	if len(messages) != 8 || !strings.Contains(last, "unanswered") || strings.Count(last, "now") != 1 {
		t.Fatalf("%d messages, the last %q", len(messages), last)
	}
	if strings.Contains(systemPrompt(skillNotes), "lownotes-edits fenced") || !strings.Contains(systemPrompt(skillResearch), "ran a live search") {
		t.Error("the instructions do not follow the skill")
	}
}

func TestNotesAreSplitAndFound(t *testing.T) {
	chunks := splitNote("n.md", "N", "intro\r\n\r\n# Um\r\ntexto\n"+strings.Repeat("linha\n", 12)+"\ndepois\n")
	var seen []string
	for _, c := range chunks {
		seen = append(seen, c.SectionTitle, strings.SplitN(c.Content, "\n", 2)[0])
	}
	if !slices.Equal(seen, []string{"Introduction", "intro", "Um", "# Um", "Um", "depois"}) || chunks[1].LineNumber != 3 || chunks[2].LineNumber != 18 {
		t.Fatalf("%q %+v", seen, chunks)
	}
	a, _, _ := onlineApp(t)
	write(t, a, "Arquitetura.md", "# Rede\nA sincronização usa Iroh.\n")
	write(t, a, "Outra.md", "# Outra\niroh de novo\n")
	var found []NoteChunk
	must0(t, asError(invoke(a, "search_vault_rag", obj{"query": "SINCRONIZAÇÃO usa iroh"}, &found)))
	if len(found) != 2 || found[0].NotePath != "Arquitetura.md" {
		t.Fatalf("found %+v", found)
	}
	must0(t, asError(invoke(a, "search_vault_rag", obj{"query": "iroh", "limit": 1}, &found)))
	if len(found) != 1 {
		t.Fatalf("limit: %d", len(found))
	}
}

func TestConversationsStayOutsideTheVault(t *testing.T) {
	a, _, _ := onlineApp(t)
	vault := *a.settings.ActiveVaultID
	history := obj{"version": 1, "activeConversationId": "c", "memory": "m", "conversations": []obj{{"id": "c", "title": "t", "createdAt": 1, "updatedAt": 2, "messages": []obj{
		{"role": "user", "content": "SEGREDO", "timestamp": "09:00"},
		{"role": "assistant", "content": "ok", "timestamp": "09:01", "edits": []obj{{"path": "P.md", "old_text": "a", "new_text": "b", "appliedPath": "P.md", "applying": false}}},
	}}}}
	must0(t, asError(invoke(a, "chat_history_save", obj{"vaultId": vault, "history": history}, nil)))
	var got ChatHistory
	must0(t, asError(invoke(a, "chat_history_get", obj{"vaultId": vault}, &got)))
	if m := got.Conversations[0].Messages; m[0].Content != "SEGREDO" || m[1].Edits[0].OldText != "a" || *m[1].Edits[0].AppliedPath != "P.md" || m[0].Drafts == nil {
		t.Fatalf("%+v", got)
	}
	_ = filepath.WalkDir(must(a.activeRoot()), func(path string, d os.DirEntry, _ error) error {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), "SEGREDO") {
			t.Errorf("the conversation is in %s", path)
		}
		return nil
	})
	must0(t, os.WriteFile(chatFile(vault), []byte("{"), 0o600))
	if err := invoke(a, "chat_history_get", obj{"vaultId": vault}, &got); err != "ai.historyCorrupt" {
		t.Fatalf("a damaged file without a backup: %q", err)
	}
	must0(t, os.Remove(chatFile(vault)))
	for _, memory := range []string{"older", "m"} {
		history["memory"] = memory
		must0(t, asError(invoke(a, "chat_history_save", obj{"vaultId": vault, "history": history}, nil)))
	}
	must0(t, os.WriteFile(chatFile(vault), []byte("{"), 0o600))
	must0(t, asError(invoke(a, "chat_history_get", obj{"vaultId": vault}, &got))) // from the backup
	for name, bad := range map[string]any{"none": nil, "version": obj{"version": 2}, "role": obj{"version": 1, "conversations": []obj{{"id": "c", "messages": []obj{{"role": "system"}}}}},
		"memory": obj{"version": 1, "memory": strings.Repeat("é", 8001)}} {
		if err := invoke(a, "chat_history_save", obj{"vaultId": vault, "history": bad}, nil); err != "ai.historyTooLarge" {
			t.Errorf("%s: %q", name, err)
		}
	}
	if err := invoke(a, "chat_history_get", obj{"vaultId": "other"}, nil); err != "ai.vaultChanged" {
		t.Errorf("another vault: %q", err)
	}
}

func TestRelatedNotesAreLinked(t *testing.T) {
	a, _, _ := onlineApp(t)
	m := newModel(t)
	write(t, a, "A.md", "# A\n")
	write(t, a, "Sub/B.md", "# B\n")
	withModel(t, a, m, false)
	m.say(200, "```json\n[\"Sub\\\\B.md\", \"A.md\", \"A.md\", \"None.md\", \"../x.md\"]\n```")
	var paths []string
	must0(t, asError(invoke(a, "ai_suggest_links", obj{"notePath": "A.md"}, &paths)))
	if !slices.Equal(paths, []string{"Sub/B.md"}) {
		t.Fatalf("suggested %q", paths)
	}
	if got := pathList("Try \"A.md\" or \"Sub/B.md\"."); !slices.Equal(got, []string{"A.md", "Sub/B.md"}) {
		t.Errorf("from a sentence: %q", got)
	}
	withModel(t, a, m, true)
	must0(t, asError(invoke(a, "create_note", obj{"path": "New.md", "title": "New"}, nil)))
	var links []LinkEdge
	for deadline := time.Now().Add(5 * time.Second); len(links) < 2 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		must0(t, asError(invoke(a, "links_get", nil, &links)))
	}
	if !slices.ContainsFunc(links, func(e LinkEdge) bool {
		return e.Source == "New.md" && e.Target == "Sub/B.md" && e.Origin == originAgent
	}) {
		t.Fatalf("links %+v", links)
	}
	m.say(500, "")
	if err := invoke(a, "ai_suggest_links", obj{"notePath": "A.md"}, nil); err != "errors.suggestLinksFailed" {
		t.Errorf("a failure: %q", err)
	}
}

type fakeWeb func(r *http.Request) (int, string)

func (f fakeWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := f(r)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestTheWebIsSearchedInTurns(t *testing.T) {
	a, _, _ := onlineApp(t)
	replies := map[string]string{
		"api.firecrawl.dev":    `{"data":{"web":[{"title":"Docs","url":"https://example.org","description":"Good"},{"title":"Bad","url":"javascript:alert(1)"}]}}`,
		"api.keenable.ai":      `{"results":[{"title":"Docs","url":"https://example.org","snippet":"Good"}]}`,
		"mcp.exa.ai":           "event: message\ndata: {\"result\":{\"content\":[{\"text\":\"Title: Docs\\nURL: https://example.org\\nHighlights:\\nGood\\n---\\nTitle: Other\"}]}}\n",
		"html.duckduckgo.com":  `<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.org&amp;rut=1">Do<b>cs</b></a><a class="result__snippet">Go<b>od</b></a>`,
		"search.lumy.live":     `{"results":[{"title":"Docs","url":"https://example.org","content":"Good"}]}`,
		"api.search.brave.com": `{"web":{"results":[{"title":"Docs","url":"https://example.org","description":"Good"}]}}`,
		"api.parallel.ai":      `{"results":[{"title":"Docs","url":"https://example.org","excerpts":["Good","x"]}]}`,
	}
	var asked []string
	fails := ""
	a.web = &http.Client{Transport: fakeWeb(func(r *http.Request) (int, string) {
		asked = append(asked, r.URL.Host)
		if body := ""; r.Body != nil {
			data, _ := io.ReadAll(r.Body)
			body = string(data)
			if !strings.Contains(body+r.URL.RawQuery, "go") {
				t.Errorf("%s was not asked: %s", r.URL.Host, body)
			}
		}
		if r.URL.Host == fails {
			return 500, ""
		}
		return 200, replies[r.URL.Host]
	})}
	settings := defaultWebSearch()
	for i := range settings.Sources {
		settings.Sources[i].Enabled, settings.Sources[i].APIKey = true, "k"
	}
	for range settings.Sources {
		results, err := a.searchWeb(t.Context(), "go  docs", settings, "pt-BR")
		if err != nil || !slices.Equal(results, []WebSource{{"Docs", "https://example.org", "Good"}}) {
			t.Errorf("%s: %+v %v", asked[len(asked)-1], results, err)
		}
	}
	if slices.Sort(asked); len(slices.Compact(asked)) != 7 {
		t.Errorf("asked %q", asked)
	}
	asked, fails = nil, "api.firecrawl.dev"
	if _, err := a.searchWeb(t.Context(), "go", settings, "en-US"); err != nil || !slices.Equal(asked, []string{"api.firecrawl.dev", "api.keenable.ai"}) {
		t.Errorf("after a failure: %v, asked %q", err, asked)
	}
	only := defaultWebSearch()
	asked, fails = nil, "html.duckduckgo.com"
	if _, err := a.searchWeb(t.Context(), "go", only, ""); err == nil || err.Error() != "ai.webSearchFailed" || len(asked) != 1 {
		t.Errorf("by default: %v, asked %q", err, asked)
	}
	only.source("duckduckgo").Enabled = false
	only.source("brave").Enabled = true // without a key
	if _, err := a.searchWeb(t.Context(), "go", only, ""); err == nil || err.Error() != "ai.webNoProviders" {
		t.Errorf("nothing on: %v", err)
	}
}
