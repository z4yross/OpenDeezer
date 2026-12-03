//go:build webapp && desktop && !windows

package main

// seeThroughSupported: the transparent window is a Windows feature for now.
func seeThroughSupported() bool { return false }

func setSystemBackdrop(bool) {}
