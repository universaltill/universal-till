//go:build wasip1

// Test guest for the import dispatcher's staged-file host functions
// (ut-docs#599). Reads the incoming "import.requested.ask" event from stdin
// — whose payload carries a plugin-scoped file HANDLE, never the file
// bytes — then pulls the whole staged file through import_file_read in a
// loop with a deliberately small fixed-size buffer (64KB, smaller than the
// test file, so the test proves chunked reading actually chunks rather
// than one big read), hashing as it goes. Writes a JSON answer to stdout —
// stdout is the answer channel for ".ask"-suffixed events, same convention
// as export_guest.
package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"

	"github.com/universaltill/universal-till/sdk/plugin"
)

// raw on purpose: the SDK always passes a real Go buffer, so it cannot make
// the out-of-bounds-dstPtr call runInvalidPtrRead needs (ut-docs#614).
//
//go:wasmimport ut import_file_read
func rawImportFileRead(handle int32, dstPtr, dstCap uint32) int32

// readBufSize is deliberately much smaller than the dispatch test's staged
// file so a correct total byte count is only reachable by looping.
const readBufSize = 64 << 10

// oversizedReadBufSize is deliberately far larger than the host's own
// importFileReadBufCap (256KB, unexported in the host package) — the
// "oversized_read" mode below claims this whole size as dstCap on a single
// import_file_read call, to prove the host clamps dstCap server-side
// regardless of what the guest claims it can hold (ut-docs#615).
const oversizedReadBufSize = 2 << 20 // 2MB

type importPayload struct {
	EntryKey   string   `json:"entry_key"`
	Entities   []string `json:"entities"`
	FileHandle int32    `json:"file_handle"`
	FileName   string   `json:"file_name"`
	FileSize   int64    `json:"file_size"`
	Mode       string   `json:"mode"`
}

// code maps an SDK result back to the host's numeric return: 0 for
// success, the negative host code for a *plugin.Error.
func code(err error) int32 {
	var e *plugin.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return -3
	}
	return 0
}

func main() {
	plugin.Run(plugin.Handlers{"*": handle})
}

func handle(ev plugin.Event) (any, error) {
	var p importPayload
	_ = ev.Decode(&p)
	f := plugin.ImportFileHandle(p.FileHandle)

	switch p.Mode {
	case "oversized_read":
		return runOversizedRead(f), nil
	case "invalid_ptr_read":
		return runInvalidPtrRead(f, p.FileHandle), nil
	case "open_member":
		return runOpenMember(f), nil
	}

	size, err := f.Size()
	if err != nil {
		size = int64(code(err))
	}

	hasher := sha256.New()
	total, reads, rerr := drain(f, hasher)
	if rerr != nil {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"import_file_read failed: %d"}`+"\n", code(rerr))), nil
	}
	cc := code(f.Close())
	cc2 := code(f.Close()) // close is idempotent: second close also returns 0

	return []byte(fmt.Sprintf(`{"ok":true,"message":"sha256=%x size=%d bytes=%d reads=%d close=%d close_again=%d","counts":{"items":%d}}`+"\n",
		hasher.Sum(nil), size, total, reads, cc, cc2, reads)), nil
}

// drain reads f to EOF through a readBufSize buffer, hashing as it goes.
func drain(f *plugin.ImportFile, h hash.Hash) (total int64, reads int, err error) {
	buf := make([]byte, readBufSize)
	for {
		n, err := f.Read(buf)
		if errors.Is(err, io.EOF) {
			return total, reads, nil
		}
		if err != nil {
			return total, reads, err
		}
		h.Write(buf[:n])
		total += int64(n)
		reads++
	}
}

// runOversizedRead issues exactly one import_file_read call against a 2MB
// buffer (oversizedReadBufSize), claiming the full 2MB as dstCap, then
// reports back exactly how many bytes the host actually wrote — the
// ut-docs#615 host-side dstCap-clamp proof. Deliberately does not loop to
// EOF or hash the content: the whole point is what happens in that ONE
// oversized call, not whether the file can eventually be drained.
func runOversizedRead(f *plugin.ImportFile) []byte {
	buf := make([]byte, oversizedReadBufSize)
	n, err := f.Read(buf)
	cc := code(f.Close())
	if err != nil && !errors.Is(err, io.EOF) {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"import_file_read failed: %d"}`+"\n", code(err)))
	}
	return []byte(fmt.Sprintf(`{"ok":true,"message":"first_read_bytes=%d close=%d","counts":{"first_read_bytes":%d}}`+"\n", n, cc, n))
}

// invalidGuestPtr is a destination address no wasip1 test module here ever
// has real memory at (this guest's own linear memory is a few pages, far
// short of 4GiB) — used to make the host's write-side bounds check fail
// deterministically without needing to know the module's exact memory size.
const invalidGuestPtr = 0xFFFFFF00

// runInvalidPtrRead is the ut-docs#614 proof: it issues ONE
// import_file_read call with a deliberately out-of-bounds dstPtr (expects
// a hostErrInvalid response and, critically, that call must not consume
// any bytes from the staged file), then reads the WHOLE file normally
// through the SDK and hashes it. If the host had already consumed bytes
// from the file cursor before discovering the bad pointer (the pre-fix
// behavior), the hash below would not match the full, untouched file
// content.
func runInvalidPtrRead(f *plugin.ImportFile, h int32) []byte {
	const probeCap = 64 // realistic dstCap; the pointer, not the size, is what's invalid
	invalidCode := rawImportFileRead(h, invalidGuestPtr, probeCap)

	hasher := sha256.New()
	total, _, err := drain(f, hasher)
	if err != nil {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"import_file_read failed after invalid-ptr probe: %d"}`+"\n", code(err)))
	}
	cc := code(f.Close())
	return []byte(fmt.Sprintf(`{"ok":true,"message":"invalid_code=%d sha256=%x bytes=%d close=%d","counts":{"invalid_code":%d,"bytes":%d}}`+"\n",
		invalidCode, hasher.Sum(nil), total, cc, int(invalidCode), int(total)))
}

// runOpenMember is the ut-docs#7470 proof through the real runtime: it opens
// two members of the staged ZIP (backup.db, then a member of the nested
// documents.zip), hashes what it reads from each, and probes the refusal
// codes a plugin has to handle.
func runOpenMember(f *plugin.ImportFile) []byte {
	db, err := f.OpenMember("backup.db")
	if err != nil {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"open backup.db: %d"}`+"\n", code(err)))
	}
	dbSize, _ := db.Size()
	dbHash := sha256.New()
	if _, _, err := drain(db, dbHash); err != nil {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"read backup.db: %d"}`+"\n", code(err)))
	}
	_ = db.Close() // a plugin holds at most four handles: free the slot
	docs, err := f.OpenMember("documents.zip")
	if err != nil {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"open documents.zip: %d"}`+"\n", code(err)))
	}
	photo, err := docs.OpenMember("img/a.jpg")
	if err != nil {
		return []byte(fmt.Sprintf(`{"ok":false,"error":"open photo: %d"}`+"\n", code(err)))
	}
	photoHash := sha256.New()
	photoBytes, _, _ := drain(photo, photoHash)
	_, missing := f.OpenMember("nope.bin")
	_, bad := f.OpenMember("../etc/passwd")
	closeCode := code(f.Close()) // closes every member too
	return []byte(fmt.Sprintf(`{"ok":true,"message":"db_size=%d db=%x photo_bytes=%d photo=%x missing=%d bad=%d close=%d","counts":{"missing":%d,"bad":%d}}`+"\n",
		dbSize, dbHash.Sum(nil), photoBytes, photoHash.Sum(nil), code(missing), code(bad), closeCode, int(code(missing)), int(code(bad))))
}
