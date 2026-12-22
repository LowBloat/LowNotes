package backend

import (
	"errors"

	"golang.org/x/sys/windows/registry"
)

const menuSupported = true

// classesKey is under HKEY_CURRENT_USER; tests use another one.
var classesKey = `Software\Classes`

// menuEntries are the keys with what Explorer puts in the place of the clicked
// item: a folder, the folder whose background was clicked, or a note.
var menuEntries = [][2]string{
	{`\Directory\shell\LowNotes`, "%1"},
	{`\Directory\Background\shell\LowNotes`, "%V"},
	{`\SystemFileAssociations\.md\shell\LowNotes`, "%1"},
	{`\SystemFileAssociations\.markdown\shell\LowNotes`, "%1"},
}

func addMenuEntries(program, label string) error {
	for _, entry := range menuEntries {
		if err := errors.Join(
			setKey(classesKey+entry[0], map[string]string{"": label, "Icon": program}),
			setKey(classesKey+entry[0]+`\command`, map[string]string{"": `"` + program + `" "` + entry[1] + `"`}),
		); err != nil {
			return err
		}
	}
	return nil
}

func setKey(path string, values map[string]string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	for name, value := range values {
		if err := key.SetStringValue(name, value); err != nil {
			return err
		}
	}
	return nil
}

func removeMenuEntries() error {
	for _, entry := range menuEntries {
		for _, path := range []string{classesKey + entry[0] + `\command`, classesKey + entry[0]} {
			if err := registry.DeleteKey(registry.CURRENT_USER, path); err != nil && !errors.Is(err, registry.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
