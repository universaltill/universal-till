package plugins

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#7470 (Tester): zip-bomb and cap cases the Dev tests did not
// cover, each at the REAL default caps where that is cheap, and each
// asserting the staged directory holds no stray file afterwards.

// eocdOffset finds the end-of-central-directory record of a small archive.
func eocdOffset(t *testing.T, b []byte) int {
	t.Helper()
	for i := len(b) - 22; i >= 0; i-- {
		if binary.LittleEndian.Uint32(b[i:]) == 0x06054b50 {
			return i
		}
	}
	t.Fatal("no EOCD in the archive")
	return -1
}

// A member whose header honestly declares 1 GiB + 1 bytes (a deflate bomb
// needs only a few KiB of compressed data for that) is refused up front at
// the production cap, before a single byte is inflated.
func TestImportOpenMember_DeclaredOverDefaultCap_7470(t *testing.T) {
	if maxImportMemberBytes != 1<<30 {
		t.Fatalf("production member cap = %d, want 1 GiB (ADR-0001 amendment)", maxImportMemberBytes)
	}
	const wantCode = hostErrQuota // -5
	bomb := buildZip(t, func(w *zip.Writer) {
		rw, err := w.CreateRaw(&zip.FileHeader{
			Name: "backup.db", Method: zip.Deflate,
			CompressedSize64: 4, UncompressedSize64: 1<<30 + 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = rw.Write([]byte{0x03, 0x00, 0x00, 0x00})
	})
	r, root := newMemberRig(t, bomb)
	if got := r.open(root, "backup.db"); got != wantCode {
		t.Fatalf("declared 1 GiB + 1 = %d, want %d", got, wantCode)
	}
	r.onlyStaged(0)
}

// The end-of-central-directory record claims 60,000 entries (above the
// 50,000 production cap) while the archive really holds one. The host must
// refuse it from the EOCD count with -5 before archive/zip parses (and
// allocates for) the directory; without the pre-count it would be -4.
func TestImportOpenMember_ForgedEntryCountRefusedBeforeParse_7470(t *testing.T) {
	if maxImportArchiveEntries != 50000 {
		t.Fatalf("production entry cap = %d, want 50000", maxImportArchiveEntries)
	}
	const claimed = 60000
	const wantCode = hostErrQuota // -5
	b := buildZip(t, func(w *zip.Writer) { addFile(t, w, "ok.txt", []byte("x"), zip.Store) })
	e := eocdOffset(t, b)
	binary.LittleEndian.PutUint16(b[e+8:], claimed)  // entries on this disk
	binary.LittleEndian.PutUint16(b[e+10:], claimed) // total entries
	r, root := newMemberRig(t, b)
	if got := r.open(root, "ok.txt"); got != wantCode {
		t.Fatalf("EOCD claiming %d entries = %d, want %d", claimed, got, wantCode)
	}
	r.onlyStaged(0)
}

// overlappingZip builds the classic overlapping-entry bomb (Fifield 2019):
// n central-directory entries, each with its own name, all pointing at the
// SAME local file. The archive is tiny but every name inflates the whole
// payload again.
func overlappingZip(t *testing.T, payload []byte, names []string) []byte {
	t.Helper()
	one := buildZip(t, func(w *zip.Writer) { addFile(t, w, names[0], payload, zip.Deflate) })
	e := eocdOffset(t, one)
	cdOff := int(binary.LittleEndian.Uint32(one[e+16:]))
	cdLen := int(binary.LittleEndian.Uint32(one[e+12:]))
	rec := one[cdOff : cdOff+cdLen]
	nameLen := int(binary.LittleEndian.Uint16(rec[28:]))
	var cd bytes.Buffer
	for _, n := range names {
		if len(n) != nameLen {
			t.Fatalf("overlapping names must share the first name's length")
		}
		c := append([]byte(nil), rec...)
		copy(c[46:46+nameLen], n)
		cd.Write(c)
	}
	eocd := append([]byte(nil), one[e:]...)
	binary.LittleEndian.PutUint16(eocd[8:], uint16(len(names)))
	binary.LittleEndian.PutUint16(eocd[10:], uint16(len(names)))
	binary.LittleEndian.PutUint32(eocd[12:], uint32(cd.Len()))
	out := append([]byte(nil), one[:cdOff]...)
	out = append(out, cd.Bytes()...)
	return append(out, eocd...)
}

// Overlapping entries all extract (each is a real, CRC-valid member), so the
// only thing that bounds them is the per-root byte budget: once spent it
// stays spent, even after every handle is closed.
func TestImportOpenMember_OverlappingEntriesBoundedByRootBudget_7470(t *testing.T) {
	payload := bytes.Repeat([]byte{0}, 64<<10) // 64 KiB of zeros, ~100 B deflated
	names := []string{"a.bin", "b.bin", "c.bin", "d.bin", "e.bin"}
	prev := maxImportRootBytes
	maxImportRootBytes = 3 * int64(len(payload)) // room for exactly three
	t.Cleanup(func() { maxImportRootBytes = prev })

	r, root := newMemberRig(t, overlappingZip(t, payload, names))
	for _, n := range names[:3] {
		h := r.open(root, n)
		if h < 0 {
			t.Fatalf("open %s = %d, want a handle (within the budget)", n, h)
		}
		if got := hostImportFileSize(r.ctx, h); got != int64(len(payload)) {
			t.Fatalf("%s size = %d, want %d", n, got, len(payload))
		}
		CloseImportFile(r.plugin, h)
	}
	for _, n := range names[3:] {
		if got := r.open(root, n); got != hostErrQuota {
			t.Fatalf("open %s past the root budget = %d, want %d", n, got, hostErrQuota)
		}
	}
	r.onlyStaged(0)
}

// Archive entries whose stored names try to escape (zip-slip) can never be
// opened, and nothing is ever written outside the staged directory: the
// extraction target is a fresh temp file, never a path built from a name.
func TestImportOpenMember_ZipSlipNamesNeverEscape_7470(t *testing.T) {
	evil := []string{"../escape.txt", "/abs.txt", "sub/../../up.txt", `..\win.txt`}
	b := buildZip(t, func(w *zip.Writer) {
		for _, n := range evil {
			addFile(t, w, n, []byte("pwned"), zip.Store)
		}
		addFile(t, w, "sub/ok.txt", []byte("fine"), zip.Store)
	})
	r, root := newMemberRig(t, b)
	parent := filepath.Dir(r.dir)
	before, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range evil {
		if got := r.open(root, n); got != hostErrInvalid {
			t.Errorf("open %q = %d, want %d", n, got, hostErrInvalid)
		}
	}
	h := r.open(root, "sub/ok.txt")
	if h < 0 {
		t.Fatalf("a nested but clean name = %d, want a handle", h)
	}
	if p, _ := importFiles.Path(r.plugin, h); filepath.Dir(p) != r.dir {
		t.Fatalf("member extracted to %q, want a flat temp file in %q", p, r.dir)
	}
	r.onlyStaged(1)
	after, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("the staged directory's parent changed: %d -> %d entries", len(before), len(after))
	}
	for _, n := range []string{"escape.txt", "abs.txt", "up.txt", "win.txt"} {
		if _, err := os.Stat(filepath.Join(parent, n)); err == nil {
			t.Fatalf("%s was written outside the staged directory", n)
		}
	}
}

// Depth at the production limit: root -> documents.zip -> photos.zip is the
// deepest allowed (2); opening a member of the depth-2 handle is -5, leaves
// no file, and the refusal is not charged to the root's open budget.
func TestImportOpenMember_DepthRefusalLeavesNoFile_7470(t *testing.T) {
	if maxImportMemberDepth != 2 {
		t.Fatalf("depth limit = %d, want 2", maxImportMemberDepth)
	}
	leaf := buildZip(t, func(w *zip.Writer) { addFile(t, w, "x.jpg", []byte("jpg"), zip.Store) })
	photos := buildZip(t, func(w *zip.Writer) { addFile(t, w, "photos.zip", leaf, zip.Store) })
	docs := buildZip(t, func(w *zip.Writer) { addFile(t, w, "documents.zip", photos, zip.Store) })
	r, root := newMemberRig(t, docs)
	h1 := r.open(root, "documents.zip")
	h2 := r.open(h1, "photos.zip")
	if h1 < 0 || h2 < 0 {
		t.Fatalf("depth 1/2 = %d/%d", h1, h2)
	}
	if got := r.open(h2, "x.jpg"); got != hostErrQuota {
		t.Fatalf("depth 3 = %d, want %d", got, hostErrQuota)
	}
	r.onlyStaged(2)
	importFiles.mu.Lock()
	b := importFiles.budget[r.plugin][root]
	importFiles.mu.Unlock()
	if b == nil || b.opens != 2 {
		t.Fatalf("root budget after a depth refusal = %+v, want 2 opens charged", b)
	}
}

// Reviewer (ut-docs#7470): archive/zip compares only the LOW 16 BITS of
// the EOCD entry count with what it parsed, and reads directory headers
// until a bad one. An EOCD claiming 3 entries over a directory of 65,539
// passes a count-only pre-check, and zip.NewReader then allocates every
// entry before the post-parse cap fires (about 2.7 GiB for a 1 GiB upload:
// an OOM on a Pi till). The pre-check must count the directory itself.
func TestImportOpenMember_WrappedEntryCountRefusedBeforeParse_7470(t *testing.T) {
	const entries = 1<<16 + 3 // uint16(real) == 3
	b := buildZip(t, func(w *zip.Writer) {
		for i := 0; i < entries; i++ {
			if _, err := w.CreateHeader(&zip.FileHeader{Name: "f", Method: zip.Store}); err != nil {
				t.Fatal(err)
			}
		}
	})
	// The writer emitted zip64 (records >= 0xFFFF). Point the classic EOCD at
	// the real directory with a 16-bit count of 3, so archive/zip never
	// consults zip64 and still accepts the archive.
	e := eocdOffset(t, b)
	loc := e - 20
	if binary.LittleEndian.Uint32(b[loc:]) != 0x07064b50 {
		t.Fatal("no zip64 locator")
	}
	z64 := int(binary.LittleEndian.Uint64(b[loc+8:]))
	dirSize := binary.LittleEndian.Uint64(b[z64+40:])
	dirOff := binary.LittleEndian.Uint64(b[z64+48:])
	binary.LittleEndian.PutUint16(b[e+8:], 3)
	binary.LittleEndian.PutUint16(b[e+10:], 3)
	binary.LittleEndian.PutUint32(b[e+12:], uint32(dirSize))
	binary.LittleEndian.PutUint32(b[e+16:], uint32(dirOff))
	if zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b))); err != nil || len(zr.File) != entries {
		t.Fatalf("crafted archive: archive/zip must accept all %d entries (err=%v)", entries, err)
	}

	path := filepath.Join(t.TempDir(), "wrapped.zip")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n, ok := zipEntryCount(f, int64(len(b)))
	if !ok || n <= maxImportArchiveEntries {
		t.Fatalf("pre-parse entry count = %d (ok=%v), want > the %d cap", n, ok, maxImportArchiveEntries)
	}

	r, root := newMemberRig(t, b)
	if got := r.open(root, "f"); got != hostErrQuota {
		t.Fatalf("wrapped-count archive = %d, want %d", got, hostErrQuota)
	}
	r.onlyStaged(0)
}

// Reviewer (ut-docs#7470): CloseAll (plugin reload) resets the handle
// counter, so a NEW upload staged while an old extraction is still running
// gets the old parent's handle number. The finished member must not be
// registered under that unrelated upload: the parent is checked by
// identity, not by number.
func TestImportOpenMember_ParentReplacedDuringExtraction_7470(t *testing.T) {
	zb := buildZip(t, func(w *zip.Writer) { addFile(t, w, "a.txt", []byte("a"), zip.Store) })
	r, root := newMemberRig(t, zb)
	other := filepath.Join(t.TempDir(), "other.upload")
	importMemberAfterExtractHook = func() {
		importFiles.CloseAll(r.plugin)
		if err := os.WriteFile(other, []byte("unrelated"), 0o600); err != nil {
			t.Error(err)
			return
		}
		h, err := OpenImportFile(r.plugin, other)
		if err != nil || h != root {
			t.Errorf("re-staged handle = %d (err %v), want the reused number %d", h, err, root)
		}
	}
	t.Cleanup(func() { importMemberAfterExtractHook = nil })
	if got := r.open(root, "a.txt"); got != hostErrNotFound {
		t.Fatalf("open whose parent was replaced = %d, want %d", got, hostErrNotFound)
	}
	if f := r.files(); len(f) != 0 {
		t.Fatalf("member file left in the staged directory: %v", f)
	}
	importMemberAfterExtractHook = nil
	if got := r.open(root, "a.txt"); got != hostErrInvalid {
		t.Fatalf("the re-staged upload is not a ZIP: open = %d, want %d", got, hostErrInvalid)
	}
}
