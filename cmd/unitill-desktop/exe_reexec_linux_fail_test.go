//go:build desktop && linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

// ut-docs#8871: after an upgrade the shell stops its server and restarts
// itself. If neither the new nor the old image starts, the window is all
// that is left and must say that the till stopped.
func TestReexecSelf_BothImagesFailSaysTillStopped(t *testing.T) {
	restore := execImage
	defer func() { execImage = restore; serverStopExpected.Store(false) }()
	var tried []string
	execImage = func(path string, _, _ []string) error {
		tried = append(tried, path)
		return errors.New("exec refused")
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reason := ""
	reexecSelf(exe, child.Process.Pid, func(r string) { reason = r })
	if len(tried) != 2 || reason != "exec refused" {
		t.Fatalf("tried %q, reason %q; want both images and the reason shown", tried, reason)
	}
}
