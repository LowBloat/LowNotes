package backend

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func makeBrain(t *testing.T, a *App, vaultID string) {
	t.Helper()
	must0(t, asError(invoke(a, "mcp_create_brain", obj{"vaultId": vaultID, "guide": "# Guide\n\nWrite briefly.\n", "index": "# Index\n\n- [[Guide]]\n"}, nil)))
}

func TestAnAIKeepsNotesInItsBrain(t *testing.T) {
	a, vaultID := mcpApp(t)
	host, root := a.host.(*fakeHost), must(a.activeRoot())
	read := func(path string) string {
		return string(must(os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))))
	}
	shareVault(t, a, true, vaultID)
	c := connectAI(t)
	c.initialize()
	do := func(tool string, args obj) obj {
		t.Helper()
		result, failure := c.call(tool, args)
		if failure != "" {
			t.Fatalf("%s: %s", tool, failure)
		}
		return result
	}
	refused := func(want, tool string, args obj) {
		t.Helper()
		if _, failure := c.call(tool, args); !strings.Contains(failure, want) {
			t.Errorf("%s %v: %q instead of %q", tool, args, failure, want)
		}
	}

	// Shared to read only, and without a brain.
	brain := do("open_brain", nil)
	if brain["index"] != nil || brain["guide"] != nil || !strings.Contains(brain["hint"].(string), "no AI brain yet") || !strings.HasPrefix(brain["you_may_change"].(string), "Nothing") {
		t.Fatalf("%v", brain)
	}
	refused("not change them", "create_note", obj{"path": "AI Brain/x.md", "content": "x"})

	makeBrain(t, a, vaultID)
	if !slices.Contains(host.events, "vault:changed null") {
		t.Fatalf("%v", host.events)
	}
	refused("not change them", "create_note", obj{"path": "AI Brain/x.md", "content": "x"})
	allowAI(t, a, "test", accessBrain)
	brain = do("open_brain", nil)
	if !strings.Contains(brain["guide"].(map[string]any)["content"].(string), "Write briefly.") || brain["index"].(map[string]any)["path"] != brainIndex ||
		brain["hint"] != nil || brain["today"] != time.Now().Format("2006-01-02") || len(brain["recent"].([]any)) != 4 ||
		!strings.Contains(brain["how_to_use"].(string), "Search before you create") || !strings.HasPrefix(brain["you_may_change"].(string), "Only") {
		t.Fatalf("%v", brain)
	}

	// Its own folder, and nothing else of the vault.
	host.events = nil
	if made := do("create_note", obj{"path": `/AI Brain\Projects\Website`, "content": "# Our new site\n\nSee [[alpha]].\n"}); made["path"] != "AI Brain/Projects/Website.md" {
		t.Fatalf("%v", made)
	}
	if !slices.Contains(host.events, "vault:changed null") {
		t.Error("the window does not hear about the new note")
	}
	if lost := do("append_to_note", obj{"path": brainIndex, "content": "- [[Website]]: the new site"})["links_without_note"]; !reflect.DeepEqual(lost, []any{"Website"}) {
		t.Errorf("%v", lost)
	}
	if fixed := do("edit_note", obj{"path": brainIndex, "old_text": "[[Website]]", "new_text": "[[AI Brain/Projects/Website|Website]]"}); len(fixed["links_without_note"].([]any)) != 0 {
		t.Errorf("%v", fixed)
	}
	do("append_to_note", obj{"path": brainIndex, "content": "- [[alpha]]"})
	if got := read(brainIndex); got != "# Index\n\n- [[Guide]]\n- [[AI Brain/Projects/Website|Website]]: the new site\n- [[alpha]]\n" {
		t.Errorf("%q", got)
	}
	do("create_note", obj{"path": "AI Brain/Lost.md", "content": "x"})
	if lost := do("open_brain", nil)["not_in_index"]; !reflect.DeepEqual(lost, []any{"AI Brain/Lost.md"}) {
		t.Errorf("%v", lost)
	}
	host.events = nil
	do("edit_note", obj{"path": brainIndex, "old_text": "the new site", "new_text": "the site"})
	if got := read(brainIndex); !strings.Contains(got, ": the site\n") {
		t.Errorf("%q", got)
	}
	if len(host.events) == 0 || !strings.HasPrefix(host.events[0], "p2p:crdt-update ") {
		t.Errorf("the open note does not change: %v", host.events)
	}
	outside := "only change notes inside"
	refused(outside, "create_note", obj{"path": "mine.md", "content": "x"})
	refused(outside, "create_note", obj{"path": "AI Brain.md", "content": "x"})
	refused(outside, "create_note", obj{"path": "AI Brains/x.md", "content": "x"})
	refused(outside, "edit_note", obj{"path": "alpha.md", "old_text": "Alpha", "new_text": "x"})
	refused(outside, "append_to_note", obj{"path": "projects/beta.md", "content": "x"})
	refused(outside, "delete_note", obj{"path": "alpha.md"})
	refused(outside, "move_note", obj{"path": "alpha.md", "new_path": "AI Brain/alpha.md"})
	refused(outside, "move_note", obj{"path": "AI Brain/Projects/Website.md", "new_path": "Website.md"})
	for _, path := range []string{"AI Brain/../alpha.md", "AI Brain/./../alpha.md", `AI Brain\..\alpha.md`, "AI Brain/.hidden.md", "AI Brain/../../x.md"} {
		refused("Invalid note path", "edit_note", obj{"path": path, "old_text": "Alpha", "new_text": "x"})
		refused("Invalid note path", "delete_note", obj{"path": path})
		refused("Invalid note path", "create_note", obj{"path": path, "content": "x"})
		refused("Invalid note path", "move_note", obj{"path": brainGuide, "new_path": path})
	}
	refused("Invalid note path", "create_note", obj{"path": "AI Brain/CON.md", "content": "x"})
	refused("already a note", "create_note", obj{"path": brainGuide, "content": "x"})
	refused("must not be empty", "create_note", obj{"path": "AI Brain/x.md", "content": " "})
	refused("must not be empty", "append_to_note", obj{"path": brainGuide, "content": ""})
	refused("at most 256 KiB", "append_to_note", obj{"path": brainGuide, "content": strings.Repeat("a", maxDraftBytes+1)})
	refused("is not in the note", "edit_note", obj{"path": brainGuide, "old_text": "nothing", "new_text": "x"})
	refused("more than once", "edit_note", obj{"path": brainGuide, "old_text": "i", "new_text": "x"})
	refused("must not be empty", "edit_note", obj{"path": brainGuide, "old_text": "", "new_text": "x"})
	refused("Note not found", "delete_note", obj{"path": "AI Brain/missing.md"})
	if read("alpha.md") != "# Alpha\n\nSee [[projects/beta]] <b>&</b>.\n" || read(brainGuide) != "# Guide\n\nWrite briefly.\n" {
		t.Errorf("a refused change was made: %q %q", read("alpha.md"), read(brainGuide))
	}

	do("move_note", obj{"path": "AI Brain/Projects/Website.md", "new_path": "AI Brain/Site"})
	if got := read(brainIndex); !strings.Contains(got, "- [[AI Brain/Site|Website]]: the site\n") {
		t.Errorf("the link is to the old name: %q", got)
	}

	// The user can undo what an AI did.
	do("delete_note", obj{"path": "AI Brain/Site.md"})
	if _, err := os.Stat(filepath.Join(root, brainFolder, "Site.md")); !os.IsNotExist(err) {
		t.Error("the note is still there")
	}
	var restored obj
	must0(t, asError(invoke(a, "undo_last_delete", nil, &restored)))
	if restored["path"] != "AI Brain/Site.md" {
		t.Errorf("%v", restored)
	}

	// All notes, once the user allows it.
	allowAI(t, a, "test", accessAll)
	do("edit_note", obj{"path": "alpha.md", "old_text": "See", "new_text": "Read"})
	do("create_note", obj{"path": "mine", "content": "x"})
	makeBrain(t, a, vaultID) // again
	if !strings.Contains(read(brainIndex), "Site") {
		t.Error("the brain was made anew")
	}
	allowAI(t, a, "test", accessRead)
	refused("not change them", "delete_note", obj{"path": "mine.md"})
	shareVault(t, a, true)
	refused("not shared", "open_brain", nil)
}

func TestAnAIAppAsksTheUserFirst(t *testing.T) {
	a, vaultID := mcpApp(t)
	host := a.host.(*fakeHost)
	shareVault(t, a, true)
	allowAI(t, a, "test", "") // forgotten
	c := connectAI(t)
	c.initialize()
	c.request("ping", obj{})
	if asking := a.askingMcp(); len(asking) != 1 || asking[0].Name != "test" || !slices.Contains(host.events, `mcp:asking [{"name":"test","title":"","access":""}]`) || host.shown.Load() != 0 {
		t.Fatalf("%v %v", asking, host.events)
	}

	// The request waits for the answer, which also shares the vault.
	answer := make(chan string, 1)
	ask := func() {
		_, failure := c.call("read_note", obj{"path": "alpha.md"})
		answer <- failure
	}
	go ask()
	for start := time.Now(); host.shown.Load() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("the window does not come to the front")
		}
	}
	select {
	case failure := <-answer:
		t.Fatalf("it did not wait: %q", failure)
	case <-time.After(100 * time.Millisecond):
	}
	must0(t, asError(invoke(a, "mcp_set_access", obj{"name": "test", "title": "Test", "access": accessRead, "vaultId": vaultID}, nil)))
	if failure := <-answer; failure != "" || len(a.askingMcp()) != 0 || !slices.Equal(a.settings.Mcp.VaultIDs, []string{vaultID}) {
		t.Fatalf("%q %v", failure, a.settings.Mcp)
	}
	if saved := a.settings.Mcp.Clients; len(saved) != 1 || saved[0] != (McpClient{"test", "Test", accessRead}) {
		t.Errorf("%v", saved)
	}

	// Refused, with the client still connected, for tools and resources.
	allowAI(t, a, "test", accessDenied)
	if _, failure := c.call("list_notes", nil); !strings.Contains(failure, "does not let") {
		t.Errorf("%q", failure)
	}
	if read := c.request("resources/read", obj{"uri": "lownotes://note/alpha.md"}); read["error"] == nil {
		t.Errorf("%v", read)
	}
	if len(a.askingMcp()) != 0 {
		t.Error("it asks again after a refusal")
	}

	// Without an answer, or with the question put off, the AI can say why.
	allowAI(t, a, "test", "")
	defer func(wait time.Duration) { mcpAnswerWait = wait }(mcpAnswerWait)
	mcpAnswerWait = 50 * time.Millisecond
	if _, failure := c.call("list_notes", nil); !strings.Contains(failure, "is asking the user") || len(a.askingMcp()) != 1 {
		t.Errorf("%q", failure)
	}
	mcpAnswerWait = time.Minute
	go ask()
	time.Sleep(100 * time.Millisecond)
	allowAI(t, a, "test", "")
	if failure := <-answer; !strings.Contains(failure, "is asking the user") {
		t.Errorf("%q", failure)
	}
	if err := asError(invoke(a, "mcp_set_access", obj{"name": "test", "access": "everything"}, nil)); err == nil || len(a.settings.Mcp.Clients) != 0 {
		t.Error("an unknown permission is accepted")
	}

	// Turned off, there is nothing left to answer.
	shareVault(t, a, false, vaultID)
	if len(a.askingMcp()) != 0 {
		t.Error("a question about an app that was disconnected")
	}
}

func TestNamesOfAIAppsAreSafeToShow(t *testing.T) {
	for name, want := range map[string]string{" Claude \u202eedoC\n": "Claude edoC", "a\x00b": "ab", strings.Repeat("ç", 80): strings.Repeat("ç", 60), "": ""} {
		if got := shownName(name); got != want {
			t.Errorf("%q: %q", name, got)
		}
	}
	a := New(&fakeHost{})
	for i := range maxMcpAsking {
		if a.askAbout(McpClient{Name: strings.Repeat("x", i)}) == nil {
			t.Fatal("refused", i)
		}
	}
	if a.askAbout(McpClient{Name: "more"}) != nil || a.askAbout(McpClient{Name: "x"}) == nil {
		t.Error("no limit to the questions")
	}
}

func TestAnAIAddsToASection(t *testing.T) {
	index := "# Index\n\n## Projects\n\n- one\n\n## People\n\n```\n## Projects\n```\n\n### Friends\n\n- Ana\n\n## Empty\n"
	for _, c := range [][3]string{
		{"Projects", "- two", "# Index\n\n## Projects\n\n- one\n- two\n\n## People\n\n```\n## Projects\n```\n\n### Friends\n\n- Ana\n\n## Empty\n"},
		{"## people", "- Bo\n", "# Index\n\n## Projects\n\n- one\n\n## People\n\n```\n## Projects\n```\n\n### Friends\n\n- Ana\n- Bo\n\n## Empty\n"},
		{"Empty", "- x", index + "\n- x\n"},
		{"New", "- x", index + "\n## New\n\n- x\n"},
		{"", "end", index + "end\n"},
	} {
		if got := appendTo(index, c[0], c[1]); got != c[2] {
			t.Errorf("%s:\n%s", c[0], got)
		}
	}
	if got := appendTo("text", "", "more"); got != "text\nmore" {
		t.Errorf("%q", got)
	}
	if got := appendTo("", "A", "b"); got != "## A\n\nb\n" {
		t.Errorf("%q", got)
	}
}

func TestEveryEditOfAnAIIsInTheHistory(t *testing.T) {
	a, vaultID := mcpApp(t)
	makeBrain(t, a, vaultID)
	allowAI(t, a, "test", accessBrain)
	c := connectAI(t)
	c.initialize()
	for _, step := range [][2]string{{"briefly", "a lot"}, {"a lot", "nothing"}, {"nothing", "in verse"}} {
		if _, failure := c.call("edit_note", obj{"path": brainGuide, "old_text": step[0], "new_text": step[1]}); failure != "" {
			t.Fatal(failure)
		}
	}
	var list obj
	must0(t, asError(invoke(a, "history_list", obj{"vaultId": vaultID, "path": brainGuide}, &list)))
	if versions := list["versions"].([]any); len(versions) != 3 {
		t.Errorf("%d versions: %v", len(versions), list)
	}
}

func TestAnAICannotChangeAVaultInOneBurst(t *testing.T) {
	budget, now := changeBudget{}, time.Now()
	for i := range mcpChangeLimit {
		if !budget.take(now.Add(time.Duration(i) * time.Millisecond)) {
			t.Fatalf("refused change %d", i)
		}
	}
	if budget.take(now.Add(59 * time.Second)) {
		t.Error("one more in the same minute")
	}
	if !budget.take(now.Add(time.Minute)) || budget.take(now.Add(time.Minute)) {
		t.Error("the first one is a minute old, the others are not")
	}
}

func TestABrainIsMadeInTheOpenVault(t *testing.T) {
	a, _ := mcpApp(t)
	if err := asError(invoke(a, "mcp_create_brain", obj{"vaultId": "another", "guide": "x", "index": "x"}, nil)); err == nil || a.settings.Mcp.Enabled {
		t.Errorf("%v", err)
	}
	if err := asError(invoke(a, "mcp_create_brain", obj{"vaultId": *a.settings.ActiveVaultID, "guide": "", "index": "x"}, nil)); err == nil || a.settings.Mcp.Enabled {
		t.Errorf("%v", err)
	}
}
