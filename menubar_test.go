package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"

	"lownotes/internal/backend"
)

func TestOnlyMacOSDrawsTheFrameOfTheWindow(t *testing.T) {
	mac, other := windowOptions("darwin"), windowOptions("windows")
	if mac.Frameless || !mac.Mac.TitleBar.FullSizeContent || !mac.Mac.TitleBar.AppearsTransparent || !mac.Mac.TitleBar.HideTitle || !other.Frameless {
		t.Errorf("%+v %+v", mac, other)
	}
	if !mac.Hidden || !other.Hidden {
		t.Error("the window must wait for the page")
	}
}

func TestTheMenuBarFollowsThePage(t *testing.T) {
	application.New(application.Options{Name: "LowNotes"}) // the standard entries have its name
	menus := func(language string, editing, split bool) []backend.MenuEntry {
		return []backend.MenuEntry{
			{Label: "LowNotes", Entries: []backend.MenuEntry{{Role: "Services"}, {Role: "Separator"}, {Role: "Hide"}, {Role: "Quit", Label: language + " quit"}, {Role: "Unknown"}}},
			{Label: language + " view", Entries: []backend.MenuEntry{
				{ID: "1.0", Label: "New", Shortcut: "CmdOrCtrl+N", Disabled: !editing},
				{ID: "1.1", Label: "Split", Checked: &split},
				{ID: "1.2", Label: "Zoom", Shortcut: "CmdOrCtrl+="},
			}},
		}
	}
	var bar menuBar
	if !bar.set(menus("en", false, true), nil) {
		t.Fatal("the first menus have to be made")
	}
	app, view := bar.menu.ItemAt(0).GetSubmenu(), bar.menu.ItemAt(1).GetSubmenu()
	if app.FindByRole(application.ServicesMenu) == nil || !app.ItemAt(1).IsSeparator() || app.ItemAt(2).Label() != "Hide LowNotes" ||
		app.FindByRole(application.Quit).Label() != "en quit" || app.ItemAt(4) != nil {
		t.Error("the application menu is wrong")
	}
	entry, split := view.ItemAt(0), view.ItemAt(1)
	if entry.Enabled() || entry.GetAccelerator() == "" || view.ItemAt(2).GetAccelerator() == "" || !split.IsCheckbox() || !split.Checked() {
		t.Error("the menu of the page is wrong")
	}

	if bar.set(menus("en", true, false), nil) || !entry.Enabled() || split.Checked() {
		t.Error("the same menus were made again, or kept their state")
	}
	split.SetChecked(true) // as Wails does when it is chosen
	if bar.restoreMark("1.1"); split.Checked() {
		t.Error("the page did not mark it")
	}
	if !bar.set(menus("pt", true, false), nil) || bar.menu.ItemAt(1).Label() != "pt view" {
		t.Error("the language did not change")
	}
}

func TestEveryStandardEntryExists(t *testing.T) {
	application.New(application.Options{Name: "LowNotes"})
	for name, role := range menuRoles {
		if item := application.NewRole(role); item == nil || item.Label() == "" {
			t.Error(name)
		}
	}
}
