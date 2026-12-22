package backend

import (
	"encoding/json"
	"sync"
	"unicode/utf8"
)

// The conversations stay on this computer, beside the settings and not in the
// vault, which other programs may copy to other places. Same format as v0.5.

const maxChatBytes = 32 << 20

type ChatDraft struct {
	Path      string  `json:"path"`
	Content   string  `json:"content"`
	SavedPath *string `json:"savedPath"`
}

type ChatEdit struct {
	NoteEdit
	AppliedPath *string `json:"appliedPath"`
}

type ChatEntry struct {
	Role             string      `json:"role"`
	Content          string      `json:"content"`
	Timestamp        string      `json:"timestamp"`
	Sources          []NoteChunk `json:"sources"`
	WebSources       []WebSource `json:"webSources"`
	Drafts           []ChatDraft `json:"drafts"`
	Edits            []ChatEdit  `json:"edits"`
	Warnings         []string    `json:"warnings"`
	VaultID          *string     `json:"vaultId"`
	AppliedLinks     *int        `json:"appliedLinks"`
	IsError          bool        `json:"isError"`
	ErrorSettingsTab *string     `json:"errorSettingsTab"`
}

type ChatConversation struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	CreatedAt uint64      `json:"createdAt"`
	UpdatedAt uint64      `json:"updatedAt"`
	Messages  []ChatEntry `json:"messages"`
}

type ChatHistory struct {
	Version              uint8              `json:"version"`
	ActiveConversationID *string            `json:"activeConversationId"`
	Conversations        []ChatConversation `json:"conversations"`
	Memory               string             `json:"memory"`
}

func newChatHistory() *ChatHistory {
	return &ChatHistory{Version: 1, Conversations: []ChatConversation{}}
}

// encode checks the limits and writes empty lists as such, not as null.
func (h *ChatHistory) encode() ([]byte, error) {
	tooLarge := cmdError("ai.historyTooLarge")
	if h == nil || h.Version != 1 || utf8.RuneCountInString(h.Memory) > 8_000 || len(h.Conversations) > 1000 {
		return nil, tooLarge
	}
	if h.Conversations == nil {
		h.Conversations = []ChatConversation{}
	}
	for i := range h.Conversations {
		chat := &h.Conversations[i]
		if chat.ID == "" || len(chat.ID) > 100 || len(chat.Title) > 200 || len(chat.Messages) > 5000 {
			return nil, tooLarge
		}
		orEmpty(&chat.Messages)
		for j := range chat.Messages {
			entry := &chat.Messages[j]
			if entry.Role != "user" && entry.Role != "assistant" || len(entry.Content) > 1<<20 || len(entry.Drafts) > 20 || len(entry.Edits) > 20 {
				return nil, tooLarge
			}
			for _, edit := range entry.Edits {
				if max(len(edit.OldText), len(edit.NewText)) > maxDraftBytes {
					return nil, tooLarge
				}
			}
			for _, draft := range entry.Drafts {
				if len(draft.Content) > maxDraftBytes {
					return nil, tooLarge
				}
			}
			orEmpty(&entry.Sources)
			orEmpty(&entry.WebSources)
			orEmpty(&entry.Drafts)
			orEmpty(&entry.Edits)
			orEmpty(&entry.Warnings)
		}
	}
	data, err := json.Marshal(h)
	if err == nil && len(data) > maxChatBytes {
		return nil, tooLarge
	}
	return data, err
}

func orEmpty[T any](list *[]T) {
	if *list == nil {
		*list = []T{}
	}
}

func decodeChats(data []byte) (*ChatHistory, error) {
	if len(data) > maxChatBytes {
		return nil, cmdError("ai.historyTooLarge")
	}
	var history *ChatHistory
	if err := json.Unmarshal(data, &history); err != nil {
		return nil, err
	}
	_, err := history.encode()
	return history, err
}

func validChats(data []byte) bool { _, err := decodeChats(data); return err == nil }

var chatsMu sync.Mutex

func loadChats(vaultID string) (*ChatHistory, error) {
	chatsMu.Lock()
	defer chatsMu.Unlock()
	data, err := readValidated(chatFile(vaultID), validChats)
	if err != nil {
		return nil, cmdError("ai.historyCorrupt")
	}
	if data == nil {
		return newChatHistory(), nil
	}
	return decodeChats(data)
}

func saveChats(vaultID string, history *ChatHistory) error {
	data, err := history.encode()
	if err != nil {
		return err
	}
	chatsMu.Lock()
	defer chatsMu.Unlock()
	return writeValidated(chatFile(vaultID), data, validChats)
}
