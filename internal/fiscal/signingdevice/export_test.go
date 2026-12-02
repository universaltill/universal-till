//go:build tsecryptovision && tsesim

package signingdevice_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

func tars(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "*.tar"))
	return m
}

// Test 28: TAR under the dir (created 0700), checksum read back, index written.
func TestExport_WritesVerifiedFiles(t *testing.T) {
	r := newRig(t, true)
	r.start()
	call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("x")))
	dir := filepath.Join(t.TempDir(), "fiscal", "exports", "serialhex")
	res, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: dir, AdminPIN: tse.SecretFromString(testAdmin)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v %v", fi, err)
	}
	if len(tars(t, dir)) != 1 || res.SHA256 == "" || res.Size == 0 || res.ToCounter < 1 {
		t.Fatalf("export result %+v tars=%v", res, tars(t, dir))
	}
	for _, n := range []string{res.File + ".sha256", "certificates.bin", "serials.bin", "index.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("missing %s", n)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	ix, err := signingdevice.ListExports(dir)
	if err != nil || len(ix) != 1 || ix[0].SHA256 != res.SHA256 {
		t.Fatalf("index %v %v", ix, err)
	}
	// While exporting, state is export_running (covered in service tests); after, ready.
	if s := r.svc.Status().State; s != signingdevice.StateReady {
		t.Fatalf("state after export %s", s)
	}
	// A second export appends.
	r.clk.Advance(5e9)
	if _, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: dir, AdminPIN: tse.SecretFromString(testAdmin)}, nil); err != nil {
		t.Fatal(err)
	}
	if ix, _ := signingdevice.ListExports(dir); len(ix) != 2 {
		t.Fatalf("index entries %d", len(ix))
	}
}

func TestExport_NeedsAdminPINWhenOthersRefused(t *testing.T) {
	r := newRig(t, true)
	r.start()
	_, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir()}, nil)
	if !errors.Is(err, signingdevice.ErrNeedAdminPIN) {
		t.Fatalf("err = %v, want ErrNeedAdminPIN", err)
	}
	// A wrong Admin PIN is counted by the guard and, after two, needs "sure".
	n := 0
	g := &signingdevice.PinGuard{Get: func(tse.UserID) int { return n }, Set: func(_ tse.UserID, v int) { n = v }}
	for i := 0; i < 2; i++ {
		_, err = r.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: tse.SecretFromString("00000000")}, g)
		if err == nil {
			t.Fatal("wrong PIN accepted")
		}
	}
	_, err = r.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: tse.SecretFromString("00000000")}, g)
	if !errors.Is(err, signingdevice.ErrNeedsSure) {
		t.Fatalf("third try = %v, want ErrNeedsSure", err)
	}
}

// Test 29: a corrupted read-back records nothing and keeps no file.
func TestExport_CorruptReadbackFails(t *testing.T) {
	r := newRig(t, true)
	r.start()
	dir := t.TempDir()
	_, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: dir, AdminPIN: tse.SecretFromString(testAdmin),
		AfterWrite: func(p string) { _ = os.WriteFile(p, []byte("tampered"), 0o600) }}, nil)
	var ee *signingdevice.ExportError
	if !errors.As(err, &ee) || ee.Reason != signingdevice.ExportReasonChecksum {
		t.Fatalf("err = %v", err)
	}
	if len(tars(t, dir)) != 0 {
		t.Fatal("a corrupt TAR was left behind")
	}
	if ix, _ := signingdevice.ListExports(dir); len(ix) != 0 {
		t.Fatal("a failed export was indexed")
	}
}

// Test 30: a fragmented export (C5, unverified) is never written truncated.
func TestExport_FragmentedIsTooLargeNeverTruncated(t *testing.T) {
	r := newRig(t, true)
	r.start()
	r.card.FragmentNextExport(1 << 20)
	dir := t.TempDir()
	_, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: dir, AdminPIN: tse.SecretFromString(testAdmin)}, nil)
	var ee *signingdevice.ExportError
	if !errors.As(err, &ee) || ee.Reason != signingdevice.ExportReasonTooLarge {
		t.Fatalf("err = %v", err)
	}
	if len(tars(t, dir)) != 0 {
		t.Fatal("truncated TAR written")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("leftovers: %s", strings.Join(names, ","))
	}
}

func TestExport_CardRemoved(t *testing.T) {
	r := newRig(t, true)
	r.start()
	r.card.RemoveCard()
	_, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: tse.SecretFromString(testAdmin)}, nil)
	var ee *signingdevice.ExportError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
}
