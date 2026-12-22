package main

import (
	"encoding/json"
	"runtime"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"lownotes/internal/backend"
)

// menuBar is the one of macOS. The page says what is in it, in its language, and
// runs what is chosen; the other systems have the menus in the title bar.
type menuBar struct {
	mu     sync.Mutex
	shape  string // what it was made of
	menu   *application.Menu
	items  map[string]*application.MenuItem // those that the page runs
	marked map[string]bool
}

// menuRoles are the entries that macOS itself runs, by the names that Tauri has for
// them. Those of the Edit menu act on the text field that has the focus.
var menuRoles = map[string]application.Role{
	"Services": application.ServicesMenu, "Hide": application.Hide, "HideOthers": application.HideOthers,
	"ShowAll": application.ShowAll, "Quit": application.Quit,
	"Undo": application.Undo, "Redo": application.Redo, "Cut": application.Cut, "Copy": application.Copy,
	"Paste": application.Paste, "SelectAll": application.SelectAll,
	"Minimize": application.Minimise, "Maximize": application.Zoom, "Fullscreen": application.ToggleFullscreen,
	"BringAllToFront": application.BringAllToFront,
}

func (h *host) SetMenuBar(menus []backend.MenuEntry) {
	if runtime.GOOS != "darwin" {
		return
	}
	h.bar.mu.Lock()
	defer h.bar.mu.Unlock()
	application.InvokeSync(func() {
		previous := h.bar.menu
		if h.bar.set(menus, h.menuChosen) {
			h.app.Menu.Set(h.bar.menu)
			if previous != nil {
				previous.Destroy()
			}
		}
	})
}

// menuChosen has the page do what the user chose.
func (h *host) menuChosen(id string) {
	h.bar.mu.Lock()
	application.InvokeSync(func() { h.bar.restoreMark(id) })
	h.bar.mu.Unlock()
	if !h.window.IsVisible() {
		h.show() // the menu bar stays when the window is closed to the tray
	}
	h.Emit("app:menu", id)
}

// set brings the menus up to date and tells whether they had to be made again. The
// page sends them for each note that is opened, almost always with the same entries:
// changing those keeps a menu open that the user is looking at.
func (b *menuBar) set(menus []backend.MenuEntry, chosen func(id string)) (made bool) {
	if shape := shapeOf(menus); b.menu == nil || shape != b.shape {
		b.shape, b.menu, made = shape, application.NewMenu(), true
		b.items, b.marked = map[string]*application.MenuItem{}, map[string]bool{}
		b.fill(b.menu, menus, chosen)
	}
	b.update(menus)
	return made
}

func shapeOf(menus []backend.MenuEntry) string {
	var plain func(entries []backend.MenuEntry) []backend.MenuEntry
	plain = func(entries []backend.MenuEntry) []backend.MenuEntry {
		result := make([]backend.MenuEntry, len(entries))
		for i, entry := range entries {
			entry.Disabled = false
			if entry.Checked != nil {
				entry.Checked = new(bool)
			}
			entry.Entries = plain(entry.Entries)
			result[i] = entry
		}
		return result
	}
	data, _ := json.Marshal(plain(menus))
	return string(data)
}

func (b *menuBar) fill(menu *application.Menu, entries []backend.MenuEntry, chosen func(id string)) {
	for _, entry := range entries {
		var item *application.MenuItem
		role, standard := menuRoles[entry.Role]
		switch {
		case len(entry.Entries) > 0:
			submenu := application.NewMenu()
			b.fill(submenu, entry.Entries, chosen)
			item = application.NewSubmenu(entry.Label, submenu)
		case entry.Role == "Separator":
			item = application.NewMenuItemSeparator()
		case standard:
			if item = application.NewRole(role); entry.Label != "" {
				item.SetLabel(entry.Label)
			}
		case entry.ID == "":
			continue // a standard entry that is not known here
		default:
			if entry.Checked != nil {
				item = application.NewMenuItemCheckbox(entry.Label, *entry.Checked)
			} else {
				item = application.NewMenuItem(entry.Label)
			}
			if entry.Shortcut != "" {
				item.SetAccelerator(entry.Shortcut)
			}
			item.OnClick(func(*application.Context) { chosen(entry.ID) })
			b.items[entry.ID] = item
		}
		menu.Append(application.NewMenuFromItems(item))
	}
}

func (b *menuBar) update(entries []backend.MenuEntry) {
	for _, entry := range entries {
		b.update(entry.Entries)
		item := b.items[entry.ID]
		if item == nil {
			continue
		}
		if item.Enabled() == entry.Disabled {
			item.SetEnabled(!entry.Disabled)
		}
		if entry.Checked != nil {
			b.marked[entry.ID] = *entry.Checked
			b.restoreMark(entry.ID)
		}
	}
}

// restoreMark undoes what Wails does to the mark of an entry that is chosen: the
// page decides, and sends nothing when the mark is to stay as it was.
func (b *menuBar) restoreMark(id string) {
	if marked, ok := b.marked[id]; ok && b.items[id].Checked() != marked {
		b.items[id].SetChecked(marked)
	}
}
