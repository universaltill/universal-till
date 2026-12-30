package procrestart

import (
	"testing"
	"time"
)

// ut-docs#1614: started by the desktop shell on Windows, the till restarts by
// ending with ShellRestartExitCode; the shell starts it again.
func TestShellRestart(t *testing.T) {
	reexecd := stubSeams(t)
	t.Setenv(EnvShellRestart, "1")
	code := make(chan int, 1)
	old := osExit
	osExit = func(c int) { code <- c }
	t.Cleanup(func() { osExit = old })
	if !Supported() || InProcess() {
		t.Fatalf("Supported=%v InProcess=%v, want true and false", Supported(), InProcess())
	}
	Restart()
	select {
	case c := <-code:
		if c != ShellRestartExitCode {
			t.Fatalf("ended with %d, want %d", c, ShellRestartExitCode)
		}
	case <-reexecd:
		t.Fatal("re-exec ran although the shell restarts the till")
	case <-time.After(2 * time.Second):
		t.Fatal("the till never ended")
	}
}

func TestNoShellRestartWithoutTheShell(t *testing.T) {
	t.Setenv(EnvShellRestart, "")
	if Supported() != execSupportedGOOS() {
		t.Fatal("Supported() must not claim a restart nobody performs")
	}
}
