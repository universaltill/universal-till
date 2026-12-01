package plugins

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/stagedupload"
)

// import_file_open_member (ut-docs#7470, ADR-0001 amendment 2026-12-01):
// opens one member of a staged ZIP as its OWN import handle of the same
// plugin, so import_file_size/read/close and db_open_import work on it
// unchanged. A .bkp backup is a ZIP holding backup.db and a nested
// documents.zip; the plugin names the member it expects.
//
// This is untrusted-archive extraction on the shop's till, so the limits
// below are the security surface:
//   - A member NAME is only a lookup key. The bytes go to a fresh temp file
//     (os.CreateTemp, 0600) in the staged parent's own directory, never to a
//     path built from the name: zip-slip cannot happen by construction. The
//     name checks stay for clean errors.
//   - Size is capped twice: the declared size up front, and the bytes
//     actually written (a header may lie). Per-upload-tree caps bound the
//     cumulative bytes, opens and nesting, whatever the compression ratio.
//   - It uses stateFrom, not stateFromAny: inside the file-rows import
//     sandbox (also run by ut-cloud) it answers -2.
//
// Return codes (the file's convention): >=0 the new handle; -1 unknown parent
// handle or no such member; -2 denied (sandbox); -3 I/O or deadline; -4 bad
// name, not a ZIP, duplicate name, directory/symlink/encrypted/unsupported
// member, or the header lied about the size or the data is corrupt; -5 a
// limit; -6 the per-plugin handle cap.

// Limits. Variables so tests can lower them.
var (
	maxImportMemberBytes    int64  = 1 << 30 // per member: = maxImportFileSize, bkpMaxDBSize
	maxImportRootBytes      int64  = 2 << 30 // cumulative per staged upload tree
	maxImportRootOpens             = 50000   // member opens per staged upload tree
	maxImportArchiveEntries uint64 = 50000   // central directory entries per archive
)

const (
	maxImportMemberDepth    = 2         // root -> documents.zip -> photo
	maxImportMemberNameLen  = 255       // bytes
	importMemberCopyBufSize = 256 << 10 // = importFileReadBufCap
)

// importMemberAfterExtractHook runs between the unlocked extraction and the
// registration (tests close the parent here). Nil in production.
var importMemberAfterExtractHook func()

// importBudget is one tree's cumulative extraction spend.
type importBudget struct {
	bytes int64
	opens int
}

// zipIndex is a handle's parsed ZIP directory.
type zipIndex struct {
	r      *zip.Reader
	byName map[string]*zip.File
	dup    map[string]bool
}

// zipIndexCell lazily builds a handle's zipIndex exactly once.
type zipIndexCell struct {
	once sync.Once
	idx  *zipIndex
	code int32 // 0 = ok, else the host code the build failed with
}

// validImportMemberName: 1..255 bytes of valid UTF-8, no NUL or backslash, a
// relative "/"-separated path with no empty, "." or ".." segment (so no
// leading or trailing slash either).
func validImportMemberName(name string) bool {
	if name == "" || len(name) > maxImportMemberNameLen || !utf8.ValidString(name) {
		return false
	}
	if strings.ContainsAny(name, "\x00\\") {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// zipEntryCount bounds the number of central-directory entries WITHOUT
// letting archive/zip parse the directory, so an archive with millions of
// entries is refused before archive/zip allocates for them. ok=false: no
// readable EOCD (not a ZIP).
//
// The declared count alone is not enough: archive/zip reads directory
// headers until a bad one and compares only the low 16 bits of the count
// (an EOCD saying 3 is satisfied by 65,539 entries). So the directory is
// also walked here, header by header through a fixed buffer, from each
// start archive/zip may pick, stopping one past the cap. The answer is the
// larger of the declared and the walked counts.
func zipEntryCount(f *os.File, size int64) (uint64, bool) {
	const eocdLen = 22
	if size < eocdLen {
		return 0, false
	}
	tail := int64(eocdLen + 0xFFFF)
	if tail > size {
		tail = size
	}
	buf := make([]byte, tail)
	if _, err := f.ReadAt(buf, size-tail); err != nil && !errors.Is(err, io.EOF) {
		return 0, false
	}
	for i := len(buf) - eocdLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(buf[i:]) != 0x06054b50 {
			continue
		}
		eocd := uint64(size - tail + int64(i))
		total := uint64(binary.LittleEndian.Uint16(buf[i+10:]))
		dirSize := uint64(binary.LittleEndian.Uint32(buf[i+12:]))
		dirOff := uint64(binary.LittleEndian.Uint32(buf[i+16:]))
		// zip64 on the same triggers archive/zip uses: the locator sits 20
		// bytes before the EOCD.
		if total == 0xFFFF || dirSize == 0xFFFFFFFF || dirOff == 0xFFFFFFFF {
			if loc := int64(i) - 20; loc >= 0 && binary.LittleEndian.Uint32(buf[loc:]) == 0x07064b50 {
				off := int64(binary.LittleEndian.Uint64(buf[loc+8:]))
				rec := make([]byte, 56)
				if off < 0 || off+56 > size {
					return 0, false
				}
				if _, err := f.ReadAt(rec, off); err != nil || binary.LittleEndian.Uint32(rec) != 0x06064b50 {
					return 0, false
				}
				eocd = uint64(off)
				total = binary.LittleEndian.Uint64(rec[32:])
				dirSize = binary.LittleEndian.Uint64(rec[40:])
				dirOff = binary.LittleEndian.Uint64(rec[48:])
			}
		}
		n := total
		// archive/zip starts at eocd-dirSize (its base offset applied) or,
		// when a header sits there, at dirOff itself: walk both.
		starts := []uint64{dirOff}
		if dirSize <= eocd {
			starts = append(starts, eocd-dirSize)
		}
		for _, start := range starts {
			if start >= uint64(size) {
				continue
			}
			if w := zipWalkDirectory(f, size, int64(start), maxImportArchiveEntries+1); w > n {
				n = w
			}
		}
		return n, true
	}
	return 0, false
}

// zipWalkDirectory counts consecutive central-directory headers from start,
// stopping at the first that is not one (as archive/zip does) or at limit.
// It never counts fewer than archive/zip would parse from the same start.
func zipWalkDirectory(f *os.File, size, start int64, limit uint64) uint64 {
	br := bufio.NewReaderSize(io.NewSectionReader(f, start, size-start), 64<<10)
	var hdr [46]byte
	var n uint64
	for n < limit {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return n
		}
		if binary.LittleEndian.Uint32(hdr[:]) != 0x02014b50 {
			return n
		}
		n++
		skip := int(binary.LittleEndian.Uint16(hdr[28:])) + int(binary.LittleEndian.Uint16(hdr[30:])) + int(binary.LittleEndian.Uint16(hdr[32:]))
		if _, err := br.Discard(skip); err != nil {
			return n
		}
	}
	return n
}

// index builds the handle's ZIP directory once. A failure is remembered as
// its host code.
func (sf *stagedImportFile) index() (*zipIndex, int32) {
	sf.zip.once.Do(func() {
		info, err := sf.f.Stat()
		if err != nil {
			sf.zip.code = hostErrInternal
			return
		}
		n, ok := zipEntryCount(sf.f, info.Size())
		if !ok {
			sf.zip.code = hostErrInvalid
			return
		}
		if n > maxImportArchiveEntries {
			sf.zip.code = hostErrQuota
			return
		}
		zr, err := zip.NewReader(sf.f, info.Size())
		if err != nil {
			sf.zip.code = hostErrInvalid
			return
		}
		if uint64(len(zr.File)) > maxImportArchiveEntries {
			sf.zip.code = hostErrQuota
			return
		}
		ix := &zipIndex{r: zr, byName: make(map[string]*zip.File, len(zr.File)), dup: map[string]bool{}}
		for _, zf := range zr.File {
			if _, seen := ix.byName[zf.Name]; seen {
				ix.dup[zf.Name] = true
				continue
			}
			ix.byName[zf.Name] = zf
		}
		sf.zip.idx = ix
	})
	return sf.zip.idx, sf.zip.code
}

// memberUsable checks a member's entry type and declared size.
func memberUsable(zf *zip.File) int32 {
	mode := zf.Mode()
	switch {
	case zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/"):
		return hostErrInvalid
	case mode&os.ModeSymlink != 0, !mode.IsRegular():
		return hostErrInvalid
	case zf.Flags&0x1 != 0: // encrypted
		return hostErrInvalid
	case zf.Method != zip.Store && zf.Method != zip.Deflate:
		return hostErrInvalid
	case zf.UncompressedSize64 > uint64(maxImportMemberBytes):
		return hostErrQuota
	}
	return 0
}

// OpenMember extracts member name of the plugin's handle parent into a new
// handle of the same plugin. See the file comment for the codes. r.mu is
// never held during I/O.
func (r *importFileRegistry) OpenMember(ctx context.Context, pluginID string, parent int32, name string) int32 {
	// 1. Under lock: the parent, the cap and the budget.
	r.mu.Lock()
	psf, ok := r.byPlugin[pluginID][parent]
	if !ok {
		r.mu.Unlock()
		return hostErrNotFound
	}
	root, depth := psf.root, psf.depth
	r.mu.Unlock()

	if !validImportMemberName(name) {
		return hostErrInvalid
	}
	if depth+1 > maxImportMemberDepth {
		return hostErrQuota
	}

	r.mu.Lock()
	if len(r.byPlugin[pluginID])+r.pending[pluginID] >= maxImportFileHandlesPerPlugin {
		r.mu.Unlock()
		return hostErrBusy
	}
	if b := r.budget[pluginID][root]; b != nil && (b.opens >= maxImportRootOpens || b.bytes >= maxImportRootBytes) {
		r.mu.Unlock()
		return hostErrQuota
	}
	r.mu.Unlock()

	// 2. Unlocked: index the ZIP and find the member.
	ix, code := psf.index()
	if code != 0 {
		return code
	}
	if ix.dup[name] {
		return hostErrInvalid
	}
	zf, ok := ix.byName[name]
	if !ok {
		return hostErrNotFound
	}
	if code := memberUsable(zf); code != 0 {
		return code
	}
	declared := int64(zf.UncompressedSize64)

	// 3. Under lock: re-check, then reserve the slot and the bytes. The
	// parent is compared by identity: CloseAll resets the handle counter,
	// so its number may now belong to an unrelated, newly staged upload.
	r.mu.Lock()
	if r.byPlugin[pluginID][parent] != psf {
		r.mu.Unlock()
		return hostErrNotFound
	}
	if len(r.byPlugin[pluginID])+r.pending[pluginID] >= maxImportFileHandlesPerPlugin {
		r.mu.Unlock()
		return hostErrBusy
	}
	if r.budget[pluginID] == nil {
		r.budget[pluginID] = map[int32]*importBudget{}
	}
	b := r.budget[pluginID][root]
	if b == nil {
		b = &importBudget{}
		r.budget[pluginID][root] = b
	}
	if b.opens >= maxImportRootOpens || b.bytes+declared > maxImportRootBytes {
		r.mu.Unlock()
		return hostErrQuota
	}
	b.opens++
	b.bytes += declared
	r.pending[pluginID]++
	r.mu.Unlock()
	release := func() {
		r.mu.Lock()
		r.pending[pluginID]--
		r.mu.Unlock()
	}

	// 4. Unlocked: extract into a fresh temp file beside the parent.
	tmp, tmpPath, code := extractMember(ctx, zf, declared, filepath.Dir(psf.path))
	if code != 0 {
		release()
		return code
	}
	if importMemberAfterExtractHook != nil {
		importMemberAfterExtractHook()
	}

	// 5. Under lock: the parent may have closed meanwhile.
	r.mu.Lock()
	r.pending[pluginID]--
	if r.byPlugin[pluginID][parent] != psf {
		r.mu.Unlock()
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return hostErrNotFound
	}
	if r.byPlugin[pluginID] == nil {
		r.byPlugin[pluginID] = map[int32]*stagedImportFile{}
	}
	h := r.next[pluginID]
	r.next[pluginID] = h + 1
	r.byPlugin[pluginID][h] = &stagedImportFile{f: tmp, path: tmpPath, parent: parent, root: root, depth: depth + 1}
	r.mu.Unlock()
	return h
}

// extractMember copies zf into a new 0600 temp file in dir, through a fixed
// buffer, stopping at declared+1 bytes. The returned file is rewound for
// reading. On any failure the file is removed.
func extractMember(ctx context.Context, zf *zip.File, declared int64, dir string) (*os.File, string, int32) {
	rc, err := zf.Open()
	if err != nil {
		return nil, "", hostErrInvalid
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(dir, stagedupload.ImportPattern)
	if err != nil {
		logging.L().Infof("[wasm] import member temp file: %v", err)
		return nil, "", hostErrInternal
	}
	fail := func(code int32) (*os.File, string, int32) {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, "", code
	}
	src := io.LimitReader(rc, declared+1)
	buf := make([]byte, importMemberCopyBufSize)
	var written int64
	for {
		if ctx.Err() != nil {
			return fail(hostErrInternal)
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				return fail(hostErrInternal)
			}
			written += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			// A short read or a CRC/size mismatch (archive/zip checks both
			// at EOF): the archive is corrupt.
			return fail(hostErrInvalid)
		}
	}
	if written != declared {
		// More than declared (the header lied) or fewer (truncated).
		return fail(hostErrInvalid)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return fail(hostErrInternal)
	}
	return tmp, tmp.Name(), 0
}

// hostImportFileOpenMember is the "ut" import_file_open_member host function.
func hostImportFileOpenMember(ctx context.Context, m api.Module, handle int32, namePtr, nameLen uint32) int32 {
	s, ok := stateFrom(ctx) // not stateFromAny: refused in the import sandbox
	if !ok {
		return stateErr(ctx)
	}
	if nameLen > maxImportMemberNameLen+1 {
		return hostErrInvalid
	}
	raw, ok := readGuest(m, namePtr, nameLen)
	if !ok {
		return hostErrInvalid
	}
	return importFiles.OpenMember(ctx, s.pluginID, handle, string(raw))
}
