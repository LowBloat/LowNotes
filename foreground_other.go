//go:build !windows

package main

func allowForeground() {}

// openV05: there, the package of v0.5 is replaced, not installed beside.
func openV05(string) bool { return false }
