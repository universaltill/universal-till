//go:build !tsecryptovision

package pages

import "github.com/universaltill/universal-till/internal/fiscal/tse"

// No driver in this build: nothing to tell the Android shell.
func announceShellDevice(tse.Device) {}

func setShellWanted(bool) {}
