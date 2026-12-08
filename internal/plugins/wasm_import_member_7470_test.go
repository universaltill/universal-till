package plugins

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/db/plugindb"
)

// ut-docs#7470: import_file_open_member opens one member of a staged ZIP as
// its own import handle (size/read/close/db_open_import work on it).

type memberRig struct {
	t      *testing.T
	ctx    context.Context
	mem    api.Module
	plugin string
	dir    string // the staged parent's directory: the only place temp files may appear
}

func newMemberRig(t *testing.T, zipBytes []byte) (*memberRig, int32) {
	t.Helper()
	plugin := "com.test.importmember." + strings.ReplaceAll(t.Name(), "/", ".")
	t.Cleanup(func() { importFiles.CloseAll(plugin) })
	dir := t.TempDir()
	path := filepath.Join(dir, "staged.upload")
	if err := os.WriteFile(path, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := OpenImportFile(plugin, path)
	if err != nil {
		t.Fatal(err)
	}
	r := &memberRig{t: t, plugin: plugin, dir: dir, mem: publishTestMemory(t)}
	r.ctx = withHostState(context.Background(), &hostState{pluginID: plugin, db: managerTestDB(t)})
	return r, h
}

func (r *memberRig) open(parent int32, name string) int32 {
	r.t.Helper()
	if !r.mem.Memory().Write(0, []byte(name)) {
		r.t.Fatal("write guest memory")
	}
	return hostImportFileOpenMember(r.ctx, r.mem, parent, 0, uint32(len(name)))
}

// files lists the staged directory, sorted.
func (r *memberRig) files() []string {
	r.t.Helper()
	ents, err := os.ReadDir(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// onlyStaged fails unless the directory holds just the staged root (plus
// wantExtra extracted members): no temp file left behind by a refusal.
func (r *memberRig) onlyStaged(wantExtra int) {
	r.t.Helper()
	if f := r.files(); len(f) != 1+wantExtra {
		r.t.Fatalf("staged directory holds %v, want the root plus %d member file(s)", f, wantExtra)
	}
}

func buildZip(t *testing.T, fill func(w *zip.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fill(w)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func addFile(t *testing.T, w *zip.Writer, name string, content []byte, method uint16) {
	t.Helper()
	fw, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: method})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
}

func sqliteBytes(t *testing.T, rows int) []byte {
	t.Helper()
	srcRoot := t.TempDir()
	m := plugindb.NewManager(srcRoot, nil)
	st, err := m.Open(context.Background(), "src", plugindb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(context.Background(), "CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := st.Exec(context.Background(), "INSERT INTO items(name) VALUES (?)", "item-"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "snap.db")
	if err := plugindb.SnapshotFile(context.Background(), filepath.Join(srcRoot, "src", plugindb.DBFileName), dest); err != nil {
		t.Fatal(err)
	}
	m.CloseAll()
	b, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readAllHandle(t *testing.T, plugin string, h int32) []byte {
	t.Helper()
	f, ok := importFiles.Get(plugin, h)
	if !ok {
		t.Fatalf("handle %d not registered", h)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A tiny SQLite plus a nested documents.zip: the .bkp shape.
func TestImportOpenMember_BackupShape_7470(t *testing.T) {
	db := sqliteBytes(t, 3)
	docs := buildZip(t, func(w *zip.Writer) { addFile(t, w, "img/a.jpg", []byte("JPEG-BYTES"), zip.Deflate) })
	r, root := newMemberRig(t, buildZip(t, func(w *zip.Writer) {
		addFile(t, w, "backup.db", db, zip.Deflate)
		addFile(t, w, "documents.zip", docs, zip.Store)
	}))

	hdb := r.open(root, "backup.db")
	if hdb < 0 {
		t.Fatalf("open backup.db = %d", hdb)
	}
	if got := hostImportFileSize(r.ctx, hdb); got != int64(len(db)) {
		t.Fatalf("size = %d, want %d", got, len(db))
	}
	// db_open_import + db_query_h work on the member handle unchanged.
	hs := &hostState{pluginID: r.plugin, db: managerTestDB(t)}
	_ = hs
	if p, ok := importFiles.Path(r.plugin, hdb); !ok || filepath.Dir(p) != r.dir || !strings.HasPrefix(filepath.Base(p), "ut-import-") {
		t.Fatalf("member temp path = %q (ok=%v), want a ut-import-* file in the staged directory", p, ok)
	}
	if got := readAllHandle(t, r.plugin, hdb); !bytes.Equal(got, db) {
		t.Fatal("member bytes differ from the archive's")
	}

	hdocs := r.open(root, "documents.zip")
	if hdocs < 0 {
		t.Fatalf("open documents.zip = %d", hdocs)
	}
	hjpg := r.open(hdocs, "img/a.jpg") // depth 2
	if hjpg < 0 {
		t.Fatalf("open img/a.jpg = %d", hjpg)
	}
	if got := readAllHandle(t, r.plugin, hjpg); string(got) != "JPEG-BYTES" {
		t.Fatalf("photo bytes = %q", got)
	}
	r.onlyStaged(3)

	// Closing the root closes every descendant and removes their files.
	CloseImportFile(r.plugin, root)
	for _, h := range []int32{hdb, hdocs, hjpg} {
		if _, ok := importFiles.Get(r.plugin, h); ok {
			t.Errorf("member handle %d survived its root's close", h)
		}
	}
	if f := r.files(); len(f) != 0 {
		t.Fatalf("files left after closing the root: %v", f)
	}
}

func TestImportOpenMember_DBOpensViaDBOpenImport_7470(t *testing.T) {
	f := newDBFixture(t)
	a := f.plugin("com.test.db.member", true, "db:own")
	db := sqliteBytes(t, 3)
	dir := t.TempDir()
	path := filepath.Join(dir, "staged.upload")
	if err := os.WriteFile(path, buildZip(t, func(w *zip.Writer) { addFile(t, w, "backup.db", db, zip.Deflate) }), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := OpenImportFile(a.pluginID, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseImportFile(a.pluginID, root) })
	ctx := withHostState(context.Background(), a)
	f.put(0, "backup.db")
	hm := hostImportFileOpenMember(ctx, f.mem, root, 0, uint32(len("backup.db")))
	if hm < 0 {
		t.Fatalf("open_member = %d", hm)
	}
	dbh := hostDBOpenImport(ctx, hm)
	if dbh < 0 {
		t.Fatalf("db_open_import(member) = %d", dbh)
	}
	n, out := f.queryH(context.Background(), a, dbh, "SELECT name FROM items ORDER BY id")
	if n <= 0 || out != `[{"name":"item-a"},{"name":"item-b"},{"name":"item-c"}]` {
		t.Fatalf("db_query_h = %d %q", n, out)
	}
	a.dbev.imports.closeAll()
}

func TestImportOpenMember_Refusals_7470(t *testing.T) {
	// A zip whose directory entry, symlink, encrypted and odd-method members
	// exist beside a good one.
	var dupZip, specials []byte
	dupZip = buildZip(t, func(w *zip.Writer) {
		addFile(t, w, "dup.txt", []byte("one"), zip.Store)
		addFile(t, w, "dup.txt", []byte("two"), zip.Store)
		addFile(t, w, "ok.txt", []byte("fine"), zip.Store)
	})
	specials = buildZip(t, func(w *zip.Writer) {
		if _, err := w.Create("adir/"); err != nil {
			t.Fatal(err)
		}
		lh := &zip.FileHeader{Name: "link"}
		lh.SetMode(os.ModeSymlink | 0o777)
		lw, _ := w.CreateHeader(lh)
		_, _ = lw.Write([]byte("/etc/passwd"))
		raw := func(name string, flags, method uint16) {
			rw, err := w.CreateRaw(&zip.FileHeader{Name: name, Flags: flags, Method: method, CompressedSize64: 3, UncompressedSize64: 3})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = rw.Write([]byte("abc"))
		}
		raw("enc.txt", 0x1, zip.Store)
		raw("odd.txt", 0, 99)
	})

	t.Run("names", func(t *testing.T) {
		r, root := newMemberRig(t, buildZip(t, func(w *zip.Writer) { addFile(t, w, "ok.txt", []byte("x"), zip.Store) }))
		for name, want := range map[string]int32{
			"missing.txt":            hostErrNotFound,
			"../x":                   hostErrInvalid,
			"/x":                     hostErrInvalid,
			"a//b":                   hostErrInvalid,
			"a/":                     hostErrInvalid,
			"a/./b":                  hostErrInvalid,
			"a\x00b":                 hostErrInvalid,
			strings.Repeat("a", 256): hostErrInvalid,
			`a\b`:                    hostErrInvalid,
			"":                       hostErrInvalid,
			"\xff\xfe":               hostErrInvalid,
			"OK.TXT":                 hostErrNotFound, // case-sensitive
		} {
			if got := r.open(root, name); got != want {
				t.Errorf("open %q = %d, want %d", name, got, want)
			}
		}
		if got := r.open(root, strings.Repeat("a", 255)); got != hostErrNotFound {
			t.Errorf("a 255-byte name is a valid name that is simply absent, got %d", got)
		}
		r.onlyStaged(0)
	})
	t.Run("handles", func(t *testing.T) {
		r, root := newMemberRig(t, buildZip(t, func(w *zip.Writer) { addFile(t, w, "ok.txt", []byte("x"), zip.Store) }))
		if got := r.open(99, "ok.txt"); got != hostErrNotFound {
			t.Errorf("unknown parent = %d, want -1", got)
		}
		// Another plugin's handle number resolves nothing.
		other := *r
		other.ctx = withHostState(context.Background(), &hostState{pluginID: r.plugin + ".other", db: managerTestDB(t)})
		if got := other.open(root, "ok.txt"); got != hostErrNotFound {
			t.Errorf("another plugin's handle = %d, want -1", got)
		}
		r.onlyStaged(0)
	})
	t.Run("not a zip", func(t *testing.T) {
		r, root := newMemberRig(t, []byte("this is not a zip archive at all"))
		if got := r.open(root, "ok.txt"); got != hostErrInvalid {
			t.Errorf("non-zip parent = %d, want -4", got)
		}
		r.onlyStaged(0)
	})
	t.Run("duplicate", func(t *testing.T) {
		r, root := newMemberRig(t, dupZip)
		if got := r.open(root, "dup.txt"); got != hostErrInvalid {
			t.Errorf("duplicate name = %d, want -4", got)
		}
		if got := r.open(root, "ok.txt"); got < 0 {
			t.Errorf("the other members still open, got %d", got)
		}
		r.onlyStaged(1)
	})
	t.Run("entry types", func(t *testing.T) {
		r, root := newMemberRig(t, specials)
		for _, name := range []string{"adir/", "link", "enc.txt", "odd.txt"} {
			want := hostErrInvalid
			if got := r.open(root, name); got != int32(want) {
				t.Errorf("open %q = %d, want %d", name, got, want)
			}
		}
		r.onlyStaged(0)
	})
}

func TestImportOpenMember_Sandbox_7470(t *testing.T) {
	r, root := newMemberRig(t, buildZip(t, func(w *zip.Writer) { addFile(t, w, "ok.txt", []byte("x"), zip.Store) }))
	r.ctx = withHostState(context.Background(), &hostState{pluginID: r.plugin, db: managerTestDB(t), fileImport: true})
	if got := r.open(root, "ok.txt"); got != hostErrDenied {
		t.Fatalf("inside the file-rows sandbox = %d, want -2", got)
	}
	r.onlyStaged(0)
}

func TestImportOpenMember_Limits_7470(t *testing.T) {
	big := bytes.Repeat([]byte("z"), 4096)
	mk := func() []byte {
		return buildZip(t, func(w *zip.Writer) {
			addFile(t, w, "big.bin", big, zip.Deflate)
			addFile(t, w, "a.txt", []byte("a"), zip.Store)
			addFile(t, w, "b.txt", []byte("b"), zip.Store)
			addFile(t, w, "c.txt", []byte("c"), zip.Store)
			addFile(t, w, "d.txt", []byte("d"), zip.Store)
		})
	}
	t.Run("declared size cap", func(t *testing.T) {
		prev := maxImportMemberBytes
		maxImportMemberBytes = 4095
		t.Cleanup(func() { maxImportMemberBytes = prev })
		r, root := newMemberRig(t, mk())
		if got := r.open(root, "big.bin"); got != hostErrQuota {
			t.Errorf("over the member cap = %d, want -5", got)
		}
		if got := r.open(root, "a.txt"); got < 0 {
			t.Errorf("a small member still opens: %d", got)
		}
		r.onlyStaged(1)
	})
	t.Run("entry count cap", func(t *testing.T) {
		prev := maxImportArchiveEntries
		maxImportArchiveEntries = 3
		t.Cleanup(func() { maxImportArchiveEntries = prev })
		r, root := newMemberRig(t, mk())
		if got := r.open(root, "a.txt"); got != hostErrQuota {
			t.Errorf("too many entries = %d, want -5", got)
		}
		r.onlyStaged(0)
	})
	t.Run("per-root budget", func(t *testing.T) {
		prev := maxImportRootBytes
		maxImportRootBytes = 2
		t.Cleanup(func() { maxImportRootBytes = prev })
		r, root := newMemberRig(t, mk())
		h1 := r.open(root, "a.txt") // 1 byte
		h2 := r.open(root, "b.txt") // 2 bytes: budget used
		if h1 < 0 || h2 < 0 {
			t.Fatalf("within budget: %d %d", h1, h2)
		}
		CloseImportFile(r.plugin, h1) // closing does not give the budget back
		CloseImportFile(r.plugin, h2)
		if got := r.open(root, "c.txt"); got != hostErrQuota {
			t.Errorf("past the budget = %d, want -5", got)
		}
		r.onlyStaged(0)
	})
	t.Run("per-root opens", func(t *testing.T) {
		prev := maxImportRootOpens
		maxImportRootOpens = 2
		t.Cleanup(func() { maxImportRootOpens = prev })
		r, root := newMemberRig(t, mk())
		for _, n := range []string{"a.txt", "b.txt"} {
			h := r.open(root, n)
			if h < 0 {
				t.Fatalf("open %s = %d", n, h)
			}
			CloseImportFile(r.plugin, h)
		}
		if got := r.open(root, "c.txt"); got != hostErrQuota {
			t.Errorf("past the open count = %d, want -5", got)
		}
	})
	t.Run("handle cap counts members", func(t *testing.T) {
		r, root := newMemberRig(t, mk())
		for _, n := range []string{"a.txt", "b.txt", "c.txt"} { // root + 3 = the cap of 4
			if h := r.open(root, n); h < 0 {
				t.Fatalf("open %s = %d", n, h)
			}
		}
		if got := r.open(root, "d.txt"); got != hostErrBusy {
			t.Errorf("a fifth handle = %d, want -6", got)
		}
		r.onlyStaged(3)
	})
	t.Run("depth", func(t *testing.T) {
		c := buildZip(t, func(w *zip.Writer) { addFile(t, w, "leaf.txt", []byte("leaf"), zip.Store) })
		b := buildZip(t, func(w *zip.Writer) { addFile(t, w, "c.zip", c, zip.Store) })
		a := buildZip(t, func(w *zip.Writer) { addFile(t, w, "b.zip", b, zip.Store) })
		r, root := newMemberRig(t, buildZip(t, func(w *zip.Writer) { addFile(t, w, "a.zip", a, zip.Store) }))
		ha := r.open(root, "a.zip") // depth 1
		hb := r.open(ha, "b.zip")   // depth 2
		if ha < 0 || hb < 0 {
			t.Fatalf("depth 1 and 2 must open: %d %d", ha, hb)
		}
		if got := r.open(hb, "c.zip"); got != hostErrQuota { // depth 3
			t.Errorf("depth 3 = %d, want -5", got)
		}
	})
}

// A member whose header understates its size must stop at declared+1 and
// leave no file; a corrupt CRC is refused the same way.
func TestImportOpenMember_LiesAndCorruption_7470(t *testing.T) {
	var deflated bytes.Buffer
	fw, _ := flate.NewWriter(&deflated, flate.BestCompression)
	_, _ = fw.Write(bytes.Repeat([]byte{0}, 1<<20))
	_ = fw.Close()
	lie := buildZip(t, func(w *zip.Writer) {
		rw, err := w.CreateRaw(&zip.FileHeader{
			Name: "liar.bin", Method: zip.Deflate, CRC32: 0,
			CompressedSize64: uint64(deflated.Len()), UncompressedSize64: 5,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = rw.Write(deflated.Bytes())
	})
	r, root := newMemberRig(t, lie)
	if got := r.open(root, "liar.bin"); got != hostErrInvalid {
		t.Fatalf("a member that inflates past its declared size = %d, want -4", got)
	}
	r.onlyStaged(0)

	payload := []byte("0123456789abcdef")
	good := buildZip(t, func(w *zip.Writer) { addFile(t, w, "x.bin", payload, zip.Store) })
	idx := bytes.Index(good, payload)
	if idx < 0 {
		t.Fatal("payload not found in the archive")
	}
	corrupt := append([]byte(nil), good...)
	corrupt[idx+3] ^= 0xff
	if crc32.ChecksumIEEE(payload) == crc32.ChecksumIEEE(corrupt[idx:idx+len(payload)]) {
		t.Fatal("corruption did not change the data")
	}
	r2, root2 := newMemberRig(t, corrupt)
	if got := r2.open(root2, "x.bin"); got != hostErrInvalid {
		t.Fatalf("corrupt CRC = %d, want -4", got)
	}
	r2.onlyStaged(0)
}

func TestImportOpenMember_Lifecycle_7470(t *testing.T) {
	zb := buildZip(t, func(w *zip.Writer) {
		addFile(t, w, "a.txt", []byte("a"), zip.Store)
		addFile(t, w, "b.txt", []byte("b"), zip.Store)
	})
	t.Run("CloseAll on disable removes everything", func(t *testing.T) {
		r, root := newMemberRig(t, zb)
		if r.open(root, "a.txt") < 0 || r.open(root, "b.txt") < 0 {
			t.Fatal("open failed")
		}
		importFiles.CloseAll(r.plugin)
		if f := r.files(); len(f) != 0 {
			t.Fatalf("files left after CloseAll: %v", f)
		}
		if got := r.open(root, "a.txt"); got != hostErrNotFound {
			t.Fatalf("open after CloseAll = %d, want -1", got)
		}
	})
	t.Run("closing a member leaves its parent", func(t *testing.T) {
		r, root := newMemberRig(t, zb)
		h := r.open(root, "a.txt")
		CloseImportFile(r.plugin, h)
		if _, ok := importFiles.Get(r.plugin, root); !ok {
			t.Fatal("the parent closed with its child")
		}
		r.onlyStaged(0)
	})
	t.Run("parent closed during extraction", func(t *testing.T) {
		r, root := newMemberRig(t, zb)
		importMemberAfterExtractHook = func() { CloseImportFile(r.plugin, root) }
		t.Cleanup(func() { importMemberAfterExtractHook = nil })
		if got := r.open(root, "a.txt"); got != hostErrNotFound {
			t.Fatalf("open racing a parent close = %d, want -1", got)
		}
		if f := r.files(); len(f) != 0 {
			t.Fatalf("files left: %v", f)
		}
	})
}

// Concurrent opens of different members share one parsed directory and
// never exceed the handle cap.
func TestImportOpenMember_Concurrent_7470(t *testing.T) {
	zb := buildZip(t, func(w *zip.Writer) {
		for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
			addFile(t, w, n+".txt", []byte(n), zip.Store)
		}
	})
	r, root := newMemberRig(t, zb)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ok, busy int
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mem := publishTestMemory(t)
			name := n + ".txt"
			mem.Memory().Write(0, []byte(name))
			got := hostImportFileOpenMember(r.ctx, mem, root, 0, uint32(len(name)))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case got >= 0:
				ok++
			case got == hostErrBusy:
				busy++
			default:
				t.Errorf("unexpected code %d", got)
			}
		}()
	}
	wg.Wait()
	if ok != 3 || busy != 3 {
		t.Fatalf("ok=%d busy=%d, want exactly 3 (root + 3 = cap 4) and 3", ok, busy)
	}
}

// A 300 MiB stored member extracts through a 256 KiB buffer: the heap does
// not grow with the member.
func TestImportOpenMember_BoundedMemory_7470(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 300 MiB archive")
	}
	const size = 300 << 20
	dir := t.TempDir()
	zpath := filepath.Join(dir, "big.zip")
	zf, err := os.Create(zpath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, _ := zw.CreateHeader(&zip.FileHeader{Name: "huge.bin", Method: zip.Store})
	chunk := make([]byte, 1<<20)
	for i := 0; i < size>>20; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zf.Close()
	plugin := "com.test.importmember.memory"
	t.Cleanup(func() { importFiles.CloseAll(plugin) })
	root, err := OpenImportFile(plugin, zpath)
	if err != nil {
		t.Fatal(err)
	}
	mem := publishTestMemory(t)
	mem.Memory().Write(0, []byte("huge.bin"))
	ctx := withHostState(context.Background(), &hostState{pluginID: plugin, db: managerTestDB(t)})

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				runtime.ReadMemStats(&ms)
				if ms.HeapAlloc > peak {
					peak = ms.HeapAlloc
				}
			}
		}
	}()
	h := hostImportFileOpenMember(ctx, mem, root, 0, 8)
	close(stop)
	<-done
	if h < 0 {
		t.Fatalf("open huge member = %d", h)
	}
	if got := hostImportFileSize(ctx, h); got != size {
		t.Fatalf("size = %d, want %d", got, size)
	}
	if peak > base.HeapAlloc && peak-base.HeapAlloc > 16<<20 {
		t.Fatalf("heap grew by %d MiB while extracting, want < 16", (peak-base.HeapAlloc)>>20)
	}
}
