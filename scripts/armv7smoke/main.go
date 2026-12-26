//go:build armv7smoke

// Command armv7smoke boots the real mobile entry point (the one the Android
// app calls), makes one HTTP request against it and prints "OK <status>".
//
// It exists for scripts/ci/guard-armv7-seccomp.sh (ut-docs#6300, ADR-0188):
// cross-built for linux/arm and run under qemu-arm with strace, the syscalls
// it makes are compared with what an Android 9 app seccomp filter allows.
// Test support only; never shipped. The build tag gives mobile.Start more time
// under the emulator (mobile/ready_timeout_armv7smoke.go); a build without it
// fails instead of being flaky.
package main

import (
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/universaltill/universal-till/mobile"
)

func fail(what string, err error) {
	fmt.Println("FAIL", what, err)
	os.Exit(1)
}

func main() {
	dir, err := os.MkdirTemp("", "armv7smoke")
	if err != nil {
		fail("tempdir", err)
	}
	defer os.RemoveAll(dir)

	began := time.Now()
	addr, err := mobile.Start(dir)
	if err != nil {
		fail("start", err)
	}
	fmt.Printf("armv7smoke: ready after %s\n", time.Since(began).Round(100*time.Millisecond))
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get("http://" + addr)
	if err != nil {
		mobile.Stop()
		fail("get", err)
	}
	resp.Body.Close()
	mobile.Stop()
	if resp.StatusCode != http.StatusOK {
		fail("status", fmt.Errorf("%d", resp.StatusCode))
	}
	fmt.Println("OK", resp.StatusCode)
}
