//go:build !windows && !linux

package backend

import "errors"

const menuSupported = false

func addMenuEntries(_, _ string) error { return errors.ErrUnsupported }
func removeMenuEntries() error         { return errors.ErrUnsupported }
