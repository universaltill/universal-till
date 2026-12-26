//go:build !wasip1

package plugin

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// FakeHost is an in-memory "ut" host for native unit tests: install it with
// UseFakeHost and call your handlers directly (or through Dispatch). It
// follows the host's buffer ABI and return codes, so the SDK's retry and
// error paths run exactly as on a till.
//
// A nil hook (HTTP, TCP, Views) answers ErrDenied, like a missing
// permission; Deny["<host function>"] denies any one call. A hook error that
// is an *Error returns its code, any other error ErrInternal. Hooks run
// without the host lock, so a hook may call the SDK itself. The host's size
// caps apply (storage 128 B keys / 64 KiB values, 256 KiB per stream read,
// 64 view_query and 64 item_image_open calls, 4 open item images per
// FakeHost — one FakeHost stands for one event).
// One FakeHost is installed process-wide: tests that use it must not run in
// parallel.
type FakeHost struct {
	mu sync.Mutex

	Storage  map[string][]byte
	Settings map[string]string
	// Secrets records secret_set calls; each is also readable via Settings.
	Secrets map[string]string
	Blobs   map[string][]byte
	// Uploads maps an upload token to the file behind it.
	Uploads map[string][]byte
	// ImportFiles maps an import file_handle to the staged file.
	ImportFiles map[int32][]byte
	// ItemImages maps an item id to its photos, as item_image_open returns
	// them (the till re-encodes; the fake hands back these bytes as is).
	// Granted unless Deny["item_image_open"].
	ItemImages map[string]ItemImageFiles

	HTTP  func(HTTPRequest) (HTTPResponse, error)
	TCP   func(host string, port int) (io.ReadWriteCloser, error)
	Views func(name string, args json.RawMessage) (json.RawMessage, error)
	// PaymentCall answers payment_provider_call and TapToPay answers
	// tap_to_pay_request (ut-docs#6455); nil → ErrDenied, as without the
	// permission or outside a bound payment dispatch.
	PaymentCall func(provider, op string, body json.RawMessage) (json.RawMessage, error)
	TapToPay    func(body json.RawMessage) (json.RawMessage, error)
	// ConnectCall answers payment_connect; nil → ErrDenied, as without the
	// permission, outside an approved action or on a till that may not connect.
	ConnectCall func(provider, op string, body json.RawMessage) (json.RawMessage, error)
	// DeviceCall answers device_call (the hardware signing device); nil →
	// ErrDenied, as without the device:signing grant.
	DeviceCall func(device string, body json.RawMessage) (json.RawMessage, error)
	// FiscalCredential answers fiscal_credential_get (the cloud-account record
	// the shop typed at the main till, ADR-0226); nil → ErrNotFound (nothing
	// stored), Deny["fiscal_credential_get"] → ErrDenied, as without the
	// "fiscal:credential" grant or outside the active signer.
	FiscalCredential json.RawMessage
	// DBExec and DBQuery stand in for the plugin's own SQLite database
	// (db_exec / db_query; the fake has no SQL engine). They receive one
	// statement that already passed the host's refusals (single statement,
	// no ATTACH/PRAGMA/VACUUM/transaction control, args decoded to nil,
	// bool, string, int64, float64 or []byte) and return the changed rows or
	// the JSON rows array. nil → ErrDenied, as without "db:own". A
	// DBQuery result over 1 MiB is ErrInvalid, as on the till. See fakedb.go.
	DBExec  func(sql string, args []any) (int64, error)
	DBQuery func(sql string, args []any) ([]byte, error)
	// ImportDBQuery answers db_query_h on a db_open_import handle: file is
	// the ImportFiles entry the handle was opened from. nil → ErrDenied.
	ImportDBQuery func(file []byte, sql string, args []any) ([]byte, error)
	// Propose answers action_propose with a proposal id (nil: ErrDenied).
	Propose func(name string, args json.RawMessage) (string, error)

	// PluginID is the manifest id: event_publish accepts only
	// "<PluginID>.<name>" types, as the till does (NewFakeHost sets
	// "com.example.plugin").
	PluginID string
	// SecretSettings are the manifest's `"type": "secret"` setting keys;
	// secret_set on any other key is ErrDenied, as on the till.
	SecretSettings map[string]bool

	// Device answers device_id_get / device_local_ips_get /
	// device_timezone_get; all empty → ErrDenied, as without "device-info".
	DeviceID       string
	DeviceIPs      []string
	DeviceTimezone string

	// Customers answers customers_names: customer id -> first name; an id
	// not in the map is "erased". nil → ErrDenied, as without
	// "customers:pick". At most 200 ids and 64 calls per event.
	Customers map[string]string

	// Plugin-records channel (ut-docs#3697). RecordCollections and
	// SnapshotCollections are the manifest's records_forward lists (empty =
	// every call is ErrDenied, as for a plugin that declares none); Replica
	// is this till's role. Outbox is what records_forward queued, in order
	// (a test may edit Status/Reason to play a main till's answer);
	// Snapshots is the stored snapshot values.
	// Plugin cloud records (ut-docs#8637). CloudSnapshotMax is the manifest's
	// declared snapshots (name -> max_bytes; empty = every put is ErrDenied);
	// CloudBlocked makes the gate answer "not allowed now"; CloudQueue holds
	// what a put queued, by name (the latest version only).
	CloudSnapshotMax map[string]int
	CloudBlocked     bool
	CloudQueue       map[string][]byte

	RecordCollections   []string
	SnapshotCollections []string
	Replica             bool
	Outbox              []FakeRecord
	Snapshots           map[string][]byte

	// InJob makes job_progress succeed (it is ErrNotFound outside a job).
	InJob bool
	Deny  map[string]bool
	// FileImport is a file-rows import ask (ADR-0164 §2): every host
	// function outside FileImportHostFunctions answers ErrDenied, as on
	// the till and in ut-cloud's import host.
	FileImport bool

	// ImportRows records import_rows_submit batches by entity. Any entity
	// is accepted unless ImportEntities is set, which then lists the ones
	// the run resolved (others are ErrDenied, as on the till).
	ImportRows     map[string][]json.RawMessage
	ImportEntities map[string]bool

	Logs      []string
	Published []PublishedEvent
	Progress  []JobReport
	// Calls counts host calls by function name.
	Calls map[string]int

	next    int32
	dbErr   string
	dbCache struct {
		key string
		out []byte
	}
	dbImports map[int32]int32
	httpCache struct{ req, resp []byte }
	streams   map[int32]*fakeStream
	tcp       map[int32]io.ReadWriteCloser
	uploads   map[int32]*fakeUpload
	importPos map[int32]int
	// memberDepth: how deep an ImportFiles entry opened by OpenMember is.
	memberDepth  map[int32]int
	memberParent map[int32]int32
	puts         map[int32]*fakePut
	gets         map[int32]*bytes.Reader
	images       map[int32]*bytes.Reader
}

// PublishedEvent is one recorded event_publish.
type PublishedEvent struct {
	Type    string
	Payload json.RawMessage
}

// JobReport is one recorded job_progress.
type JobReport struct {
	Pct int
	Key string
}

// ItemImageFiles is one FakeHost item's photos; nil = none of that role.
// The "ref" role is AIRef when set, else Thumb, as on the till.
type ItemImageFiles struct {
	AIRef, Thumb []byte
}

type fakeStream struct {
	req  HTTPRequest
	body bytes.Buffer
	resp *HTTPResponse
	rd   *bytes.Reader
}

type fakeUpload struct {
	token string
	r     *bytes.Reader
}

type fakePut struct {
	name string
	buf  bytes.Buffer
}

// NewFakeHost returns a FakeHost with every map ready to fill.
func NewFakeHost() *FakeHost {
	return &FakeHost{
		Storage: map[string][]byte{}, Settings: map[string]string{}, Secrets: map[string]string{},
		PluginID: "com.example.plugin",
		Blobs:    map[string][]byte{}, Uploads: map[string][]byte{}, ImportFiles: map[int32][]byte{},
		ItemImages: map[string]ItemImageFiles{}, Snapshots: map[string][]byte{}, images: map[int32]*bytes.Reader{},
		SecretSettings: map[string]bool{}, Deny: map[string]bool{}, Calls: map[string]int{},
		streams: map[int32]*fakeStream{}, tcp: map[int32]io.ReadWriteCloser{},
		uploads: map[int32]*fakeUpload{}, importPos: map[int32]int{},
		puts: map[int32]*fakePut{}, gets: map[int32]*bytes.Reader{},
	}
}

// The host's caps (internal/data, internal/plugins) the fake enforces.
const (
	storageKeyMax   = 128
	storageValueMax = 64 << 10
	storageKeysMax  = 1024
	streamChunkMax  = 256 << 10
	viewNameMax     = 128
	viewArgsMax     = 4 << 10
	viewCallsMax    = 64
	secretKeyMax    = 128
	itemIDMax       = 128
	itemOpensMax    = 64
	itemHandlesMax  = 4
)

var (
	eventNameRe   = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)+$`)
	uploadTokenRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Cleaner is the part of testing.TB UseFakeHost needs.
type Cleaner interface{ Cleanup(func()) }

var (
	hostMu sync.Mutex
	host   *FakeHost
)

// UseFakeHost installs h for the rest of the test and restores the previous
// host when it ends.
func UseFakeHost(t Cleaner, h *FakeHost) {
	hostMu.Lock()
	prev := host
	host = h
	hostMu.Unlock()
	t.Cleanup(func() {
		hostMu.Lock()
		host = prev
		hostMu.Unlock()
	})
}

// enter locks the installed host for one call; denied reports Deny[op].
func enter(op string) (*FakeHost, bool) {
	hostMu.Lock()
	h := host
	hostMu.Unlock()
	if h == nil {
		panic("plugin: no host outside wasm — call plugin.UseFakeHost in the test")
	}
	h.mu.Lock()
	h.Calls[op]++
	return h, h.Deny[op] || (h.FileImport && !fileImportAllowed(op))
}

func fileImportAllowed(op string) bool {
	for _, f := range FileImportHostFunctions {
		if f == op {
			return true
		}
	}
	return false
}

func (h *FakeHost) handle() int32 { h.next++; return h.next }

// unlocked runs a test hook without the host lock, so the hook may call the
// SDK (a logging test server, a net.Pipe peer driven through the SDK).
func (h *FakeHost) unlocked(f func()) {
	h.mu.Unlock()
	defer h.mu.Lock()
	f()
}

func capRead(dst []byte) []byte {
	if len(dst) > streamChunkMax {
		return dst[:streamChunkMax]
	}
	return dst
}

// fill is the buffer ABI: min(len, cap) bytes in, full length back.
func fill(dst, data []byte) int32 {
	copy(dst, data)
	return int32(len(data))
}

func hookCode(err error) int32 {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ErrInternal.Code
}

func rawLogWrite(msg []byte) {
	h, _ := enter("log_write")
	defer h.mu.Unlock()
	h.Logs = append(h.Logs, string(msg))
}

func rawStorageGet(key, dst []byte) int32 {
	h, denied := enter("storage_get")
	defer h.mu.Unlock()
	switch v, ok := h.Storage[string(key)]; {
	case len(key) == 0:
		return ErrInvalid.Code
	case denied:
		return ErrDenied.Code
	case !ok:
		return ErrNotFound.Code
	default:
		return fill(dst, v)
	}
}

func rawStorageSet(key, val []byte) int32 {
	h, denied := enter("storage_set")
	defer h.mu.Unlock()
	switch {
	case len(key) == 0 || len(key) > storageKeyMax || len(val) > storageValueMax:
		return ErrInvalid.Code
	case denied:
		return ErrDenied.Code
	}
	// Same rule as the host (data.PluginRepo.StorageSet): the cap counts the
	// OTHER keys, so overwriting an existing key at the cap works and only a
	// new key is refused with -4 (ut-docs#6438).
	if _, exists := h.Storage[string(key)]; !exists && len(h.Storage) >= storageKeysMax {
		return ErrInvalid.Code
	}
	h.Storage[string(key)] = bytes.Clone(val)
	return 0
}

func rawSettingsGet(key, dst []byte) int32 {
	h, denied := enter("settings_get")
	defer h.mu.Unlock()
	switch v, ok := h.Settings[string(key)]; {
	case len(key) == 0:
		return ErrInvalid.Code
	case denied:
		return ErrDenied.Code
	case !ok:
		return ErrNotFound.Code
	default:
		return fill(dst, []byte(v))
	}
}

func rawSecretSet(key, val []byte) int32 {
	h, denied := enter("secret_set")
	defer h.mu.Unlock()
	switch {
	case denied || !h.SecretSettings[string(key)]:
		return ErrDenied.Code
	case len(key) == 0 || len(key) > secretKeyMax || len(val) > 64<<10 || !utf8.Valid(key) || !utf8.Valid(val):
		return ErrInvalid.Code
	}
	h.Secrets[string(key)] = string(val)
	h.Settings[string(key)] = string(val)
	return 0
}

func (h *FakeHost) doHTTP(req HTTPRequest) (*HTTPResponse, int32) {
	if h.HTTP == nil {
		return nil, ErrDenied.Code
	}
	if req.Method == "" {
		req.Method = "GET"
	}
	var resp HTTPResponse
	var err error
	h.unlocked(func() { resp, err = h.HTTP(req) })
	if err != nil {
		return nil, hookCode(err)
	}
	return &resp, 0
}

func decodeWireRequest(raw []byte) (HTTPRequest, bool) {
	var w wireRequest
	if json.Unmarshal(raw, &w) != nil {
		return HTTPRequest{}, false
	}
	r := HTTPRequest{Method: w.Method, URL: w.URL, Headers: w.Headers, ReportNotSent: w.NotSent}
	if w.BodyB64 != "" {
		var err error
		if r.Body, err = base64Decode(w.BodyB64); err != nil {
			return HTTPRequest{}, false
		}
	}
	return r, true
}

// rawHTTPRequest mirrors the host's retry cache: a too-small first buffer
// caches the response, and the identical retry replays it without calling
// the HTTP hook again (ut-docs#754).
func rawHTTPRequest(raw, dst []byte) int32 {
	h, denied := enter("http_request")
	defer h.mu.Unlock()
	if denied {
		return ErrDenied.Code
	}
	if h.httpCache.resp != nil && bytes.Equal(h.httpCache.req, raw) {
		resp := h.httpCache.resp
		if len(dst) >= len(resp) {
			h.httpCache.req, h.httpCache.resp = nil, nil
		}
		return fill(dst, resp)
	}
	req, ok := decodeWireRequest(raw)
	if !ok {
		return ErrInvalid.Code
	}
	resp, code := h.doHTTP(req)
	if code != 0 {
		return code
	}
	out, _ := json.Marshal(wireResponse{Status: resp.Status, Headers: resp.Headers, BodyB64: base64Encode(resp.Body)})
	if len(out) > len(dst) {
		h.httpCache.req, h.httpCache.resp = bytes.Clone(raw), out
	}
	return fill(dst, out)
}

func rawHTTPOpen(raw []byte) int32 {
	h, denied := enter("http_open")
	defer h.mu.Unlock()
	if denied || h.HTTP == nil {
		return ErrDenied.Code
	}
	req, ok := decodeWireRequest(raw)
	if !ok {
		return ErrInvalid.Code
	}
	if len(h.streams) >= 4 {
		return ErrBusy.Code
	}
	id := h.handle()
	h.streams[id] = &fakeStream{req: req}
	return id
}

func rawHTTPWrite(id int32, b []byte) int32 {
	h, denied := enter("http_write")
	defer h.mu.Unlock()
	s, ok := h.streams[id]
	switch {
	case denied:
		return ErrDenied.Code
	case !ok:
		return ErrNotFound.Code
	case s.resp != nil:
		return ErrInvalid.Code
	}
	s.body.Write(b)
	return int32(len(b))
}

// send runs the request on the stream's first status/read.
func (h *FakeHost) send(id int32) (*fakeStream, int32) {
	s, ok := h.streams[id]
	if !ok {
		return nil, ErrNotFound.Code
	}
	if s.resp == nil {
		req := s.req
		req.Body = s.body.Bytes()
		resp, code := h.doHTTP(req)
		if code != 0 {
			delete(h.streams, id)
			return nil, code
		}
		s.resp, s.rd = resp, bytes.NewReader(resp.Body)
	}
	return s, 0
}

func rawHTTPStatus(id int32, dst []byte) int32 {
	h, denied := enter("http_status")
	defer h.mu.Unlock()
	if denied {
		return ErrDenied.Code
	}
	s, code := h.send(id)
	if code != 0 {
		return code
	}
	out, _ := json.Marshal(HTTPStatus{Status: s.resp.Status, Headers: s.resp.Headers})
	return fill(dst, out)
}

func rawHTTPRead(id int32, dst []byte) int32 {
	h, denied := enter("http_read")
	defer h.mu.Unlock()
	switch {
	case denied:
		return ErrDenied.Code
	case len(dst) == 0:
		return ErrInvalid.Code
	}
	s, code := h.send(id)
	if code != 0 {
		return code
	}
	n, _ := s.rd.Read(capRead(dst))
	return int32(n)
}

func rawHTTPClose(id int32) int32 {
	h, _ := enter("http_close")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	if _, ok := h.streams[id]; !ok {
		return ErrNotFound.Code
	}
	delete(h.streams, id)
	return 0
}

func rawTCPOpen(hostname []byte, port, _ uint32) int32 {
	h, denied := enter("tcp_open")
	defer h.mu.Unlock()
	if denied || h.TCP == nil {
		return ErrDenied.Code
	}
	if len(h.tcp) >= 4 {
		return ErrInvalid.Code // the host answers -4 to a fifth TCP handle
	}
	var c io.ReadWriteCloser
	var err error
	h.unlocked(func() { c, err = h.TCP(string(hostname), int(port)) })
	if err != nil {
		return hookCode(err)
	}
	id := h.handle()
	h.tcp[id] = c
	return id
}

func rawTCPWrite(id int32, b []byte) int32 {
	h, denied := enter("tcp_write")
	defer h.mu.Unlock()
	c, ok := h.tcp[id]
	switch {
	case !ok:
		return ErrNotFound.Code
	case denied:
		return ErrDenied.Code
	}
	var n int
	var err error
	h.unlocked(func() { n, err = c.Write(b) })
	if err != nil {
		return ErrInternal.Code
	}
	return int32(n)
}

func rawTCPRead(id int32, dst []byte, _ uint32) int32 {
	h, denied := enter("tcp_read")
	defer h.mu.Unlock()
	c, ok := h.tcp[id]
	switch {
	case !ok:
		return ErrNotFound.Code
	case denied:
		return ErrDenied.Code
	}
	var n int
	var err error
	h.unlocked(func() { n, err = c.Read(capRead(dst)) })
	if err != nil && n == 0 {
		return ErrInternal.Code // the till reports a closed peer as -3, never EOF
	}
	return int32(n)
}

func rawTCPClose(id int32) int32 {
	h, _ := enter("tcp_close")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	if c, ok := h.tcp[id]; ok {
		delete(h.tcp, id)
		h.unlocked(func() { _ = c.Close() })
	}
	return 0
}

func rawImportFileSize(id int32) int64 {
	h, _ := enter("import_file_size")
	defer h.mu.Unlock()
	f, ok := h.ImportFiles[id]
	if !ok {
		return int64(ErrNotFound.Code)
	}
	return int64(len(f))
}

func rawImportFileRead(id int32, dst []byte) int32 {
	h, _ := enter("import_file_read")
	defer h.mu.Unlock()
	f, ok := h.ImportFiles[id]
	if !ok {
		return ErrNotFound.Code
	}
	n := copy(dst, f[h.importPos[id]:])
	h.importPos[id] += n
	return int32(n)
}

func rawImportFileClose(id int32) int32 {
	h, _ := enter("import_file_close")
	defer h.mu.Unlock()
	// Closing a handle closes the members opened from it (as the till does).
	var drop func(int32)
	drop = func(x int32) {
		for c, p := range h.memberParent {
			if p == x {
				drop(c)
			}
		}
		delete(h.ImportFiles, x)
		delete(h.importPos, x)
		delete(h.memberParent, x)
		delete(h.memberDepth, x)
	}
	drop(id)
	return 0
}

// Fake limits mirror the till's (internal/plugins/wasm_import_member.go).
const (
	fakeMemberMaxName  = 255
	fakeMemberMaxBytes = 1 << 30
	fakeMemberMaxDepth = 2
)

func validMemberName(name string) bool {
	if name == "" || len(name) > fakeMemberMaxName || !utf8.ValidString(name) || strings.ContainsAny(name, "\x00\\") {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func rawImportFileOpenMember(id int32, name []byte) int32 {
	h, denied := enter("import_file_open_member")
	defer h.mu.Unlock()
	if denied {
		return ErrDenied.Code
	}
	parent, ok := h.ImportFiles[id]
	switch {
	case !ok:
		return ErrNotFound.Code
	case !validMemberName(string(name)):
		return ErrInvalid.Code
	case h.memberDepth[id] >= fakeMemberMaxDepth:
		return ErrQuota.Code
	}
	zr, err := zip.NewReader(bytes.NewReader(parent), int64(len(parent)))
	if err != nil {
		return ErrInvalid.Code
	}
	var found *zip.File
	for _, zf := range zr.File {
		if zf.Name != string(name) {
			continue
		}
		if found != nil {
			return ErrInvalid.Code // duplicate name
		}
		found = zf
	}
	switch {
	case found == nil:
		return ErrNotFound.Code
	case found.FileInfo().IsDir(), found.Mode()&os.ModeSymlink != 0, found.Flags&0x1 != 0,
		found.Method != zip.Store && found.Method != zip.Deflate:
		return ErrInvalid.Code
	case found.UncompressedSize64 > fakeMemberMaxBytes:
		return ErrQuota.Code
	}
	rc, err := found.Open()
	if err != nil {
		return ErrInvalid.Code
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, int64(found.UncompressedSize64)+1))
	if err != nil || uint64(len(body)) != found.UncompressedSize64 {
		return ErrInvalid.Code
	}
	nid := h.handle()
	for _, taken := h.ImportFiles[nid]; taken; _, taken = h.ImportFiles[nid] {
		nid = h.handle()
	}
	h.ImportFiles[nid] = body
	if h.memberDepth == nil {
		h.memberDepth, h.memberParent = map[int32]int{}, map[int32]int32{}
	}
	h.memberDepth[nid] = h.memberDepth[id] + 1
	h.memberParent[nid] = id
	return nid
}

func rawUploadOpen(tok []byte) int32 {
	h, _ := enter("upload_open")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	f, ok := h.Uploads[string(tok)]
	switch {
	case !uploadTokenRe.Match(tok):
		return ErrInvalid.Code
	case !ok:
		return ErrNotFound.Code
	case len(h.uploads) >= 8:
		return ErrBusy.Code
	}
	id := h.handle()
	h.uploads[id] = &fakeUpload{token: string(tok), r: bytes.NewReader(f)}
	return id
}

func rawUploadRead(id int32, dst []byte) int32 {
	h, _ := enter("upload_read")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	u, ok := h.uploads[id]
	if !ok {
		return ErrNotFound.Code
	}
	n, _ := u.r.Read(capRead(dst))
	return int32(n)
}

// rawUploadClose consumes the token: every handle on that file closes.
func rawUploadClose(id int32) int32 {
	h, _ := enter("upload_close")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	if u, ok := h.uploads[id]; ok {
		delete(h.Uploads, u.token)
		for k, o := range h.uploads {
			if o.token == u.token {
				delete(h.uploads, k)
			}
		}
	}
	return 0
}

func rawViewQuery(name, args, dst []byte) int32 {
	h, denied := enter("view_query")
	defer h.mu.Unlock()
	if denied || h.Views == nil {
		return ErrDenied.Code
	}
	switch {
	case len(name) == 0 || len(name) > viewNameMax || len(args) > viewArgsMax || !json.Valid(args):
		return ErrInvalid.Code
	case h.Calls["view_query"] > viewCallsMax:
		return ErrQuota.Code
	}
	var out json.RawMessage
	var err error
	views, a := h.Views, bytes.Clone(args)
	h.unlocked(func() { out, err = views(string(name), a) })
	if err != nil {
		return hookCode(err)
	}
	if out == nil {
		out = json.RawMessage("[]")
	}
	return fill(dst, out)
}

func rawActionPropose(name, args, dst []byte) int32 {
	h, denied := enter("action_propose")
	defer h.mu.Unlock()
	if denied || h.Propose == nil {
		return ErrDenied.Code
	}
	if len(name) == 0 || len(name) > 128 || !json.Valid(args) {
		return ErrInvalid.Code
	}
	var id string
	var err error
	propose, a := h.Propose, bytes.Clone(args)
	h.unlocked(func() { id, err = propose(string(name), a) })
	if err != nil {
		return hookCode(err)
	}
	out, _ := json.Marshal(map[string]string{"proposal": id})
	return fill(dst, out)
}

func validBlobName(name []byte) bool {
	if len(name) == 0 || len(name) > 128 || string(name) == "." || string(name) == ".." || name[len(name)-1] == '.' {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func rawBlobPutOpen(name []byte) int32 {
	h, denied := enter("blob_put_open")
	defer h.mu.Unlock()
	switch {
	case denied:
		return ErrDenied.Code
	case !validBlobName(name):
		return ErrInvalid.Code
	case len(h.puts)+len(h.gets) >= 8:
		return ErrBusy.Code
	}
	id := h.handle()
	h.puts[id] = &fakePut{name: string(name)}
	return id
}

func rawBlobWrite(id int32, b []byte) int32 {
	h, denied := enter("blob_write")
	defer h.mu.Unlock()
	p, ok := h.puts[id]
	switch {
	case denied:
		return ErrDenied.Code
	case !ok:
		return ErrNotFound.Code
	}
	p.buf.Write(b)
	return int32(len(b))
}

func rawBlobCommit(id int32) int32 {
	h, denied := enter("blob_commit")
	defer h.mu.Unlock()
	p, ok := h.puts[id]
	switch {
	case denied:
		return ErrDenied.Code
	case !ok:
		return ErrNotFound.Code
	}
	delete(h.puts, id)
	h.Blobs[p.name] = bytes.Clone(p.buf.Bytes())
	return 0
}

func rawBlobGetOpen(name []byte) int32 {
	h, denied := enter("blob_get_open")
	defer h.mu.Unlock()
	b, ok := h.Blobs[string(name)]
	switch {
	case denied:
		return ErrDenied.Code
	case !validBlobName(name):
		return ErrInvalid.Code
	case !ok:
		return ErrNotFound.Code
	case len(h.puts)+len(h.gets) >= 8:
		return ErrBusy.Code
	}
	id := h.handle()
	h.gets[id] = bytes.NewReader(b)
	return id
}

// rawBlobRead releases the handle at end of blob, as the host does.
func rawBlobRead(id int32, dst []byte) int32 {
	h, denied := enter("blob_read")
	defer h.mu.Unlock()
	r, ok := h.gets[id]
	switch {
	case denied:
		return ErrDenied.Code
	case !ok:
		return ErrNotFound.Code
	case len(dst) == 0:
		return ErrInvalid.Code
	}
	n, _ := r.Read(capRead(dst))
	if n == 0 {
		delete(h.gets, id)
	}
	return int32(n)
}

func rawBlobDelete(name []byte) int32 {
	h, denied := enter("blob_delete")
	defer h.mu.Unlock()
	_, ok := h.Blobs[string(name)]
	switch {
	case denied:
		return ErrDenied.Code
	case !validBlobName(name):
		return ErrInvalid.Code
	case !ok:
		return ErrNotFound.Code
	}
	delete(h.Blobs, string(name))
	return 0
}

func rawBlobList(dst []byte) int32 {
	h, denied := enter("blob_list")
	defer h.mu.Unlock()
	if denied {
		return ErrDenied.Code
	}
	list := make([]BlobInfo, 0, len(h.Blobs))
	for n, b := range h.Blobs {
		list = append(list, BlobInfo{Name: n, Size: int64(len(b))})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	out, _ := json.Marshal(list)
	return fill(dst, out)
}

func rawItemImageOpen(id, role []byte) int32 {
	h, denied := enter("item_image_open")
	defer h.mu.Unlock()
	switch {
	case h.Calls["item_image_open"] > itemOpensMax:
		return ErrQuota.Code
	case denied:
		return ErrDenied.Code
	case len(id) == 0 || len(id) > itemIDMax || bytes.ContainsAny(id, `/\.`):
		return ErrInvalid.Code
	}
	f := h.ItemImages[string(id)]
	var img []byte
	switch string(role) {
	case "ai_ref":
		img = f.AIRef
	case "thumb":
		img = f.Thumb
	case "ref":
		img = f.AIRef
		if img == nil {
			img = f.Thumb
		}
	default:
		return ErrInvalid.Code
	}
	switch {
	case len(h.images) >= itemHandlesMax:
		return ErrBusy.Code
	case img == nil:
		return ErrNotFound.Code
	}
	n := h.handle()
	h.images[n] = bytes.NewReader(bytes.Clone(img))
	return n
}

// rawItemImageRead releases the handle at the end, as the host does.
func rawItemImageRead(id int32, dst []byte) int32 {
	// The host checks view:inventory on open only, never on a read, so
	// Deny["item_image_read"] has no effect here either (#4005 review).
	h, _ := enter("item_image_read")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	r, ok := h.images[id]
	switch {
	case !ok:
		return ErrNotFound.Code
	case len(dst) == 0:
		return ErrInvalid.Code
	}
	n, _ := r.Read(capRead(dst))
	if n == 0 {
		delete(h.images, id)
	}
	return int32(n)
}

func rawImportRowsSubmit(batch []byte) int32 {
	h, denied := enter("import_rows_submit")
	defer h.mu.Unlock()
	var b struct {
		Entity string            `json:"entity"`
		Rows   []json.RawMessage `json:"rows"`
	}
	switch {
	case denied:
		return ErrDenied.Code
	case json.Unmarshal(batch, &b) != nil || b.Entity == "":
		return ErrInvalid.Code
	case h.ImportEntities != nil && !h.ImportEntities[b.Entity]:
		return ErrDenied.Code
	case len(b.Rows) > ImportRowsMaxPerCall:
		return ErrQuota.Code
	}
	if h.ImportRows == nil {
		h.ImportRows = map[string][]json.RawMessage{}
	}
	h.ImportRows[b.Entity] = append(h.ImportRows[b.Entity], b.Rows...)
	return int32(len(b.Rows))
}

func rawEventPublish(typ, payload []byte) int32 {
	h, denied := enter("event_publish")
	defer h.mu.Unlock()
	switch {
	case len(typ) > 256 || len(payload) > 64<<10:
		return ErrInvalid.Code
	case denied:
		return ErrDenied.Code
	case !eventNameRe.Match(typ) || !bytes.HasPrefix(typ, []byte(h.PluginID+".")):
		return ErrDenied.Code // the till's own-namespace rule (ADR-0121 §2)
	case len(payload) > 0 && !json.Valid(payload):
		return ErrInvalid.Code
	}
	p := json.RawMessage("null")
	if len(payload) > 0 {
		p = bytes.Clone(payload)
	}
	h.Published = append(h.Published, PublishedEvent{Type: string(typ), Payload: p})
	return 0
}

func rawJobProgress(pct uint32, key []byte) int32 {
	h, _ := enter("job_progress")
	defer h.mu.Unlock()
	if h.FileImport {
		return ErrDenied.Code
	}
	switch {
	case !h.InJob:
		return ErrNotFound.Code
	case len(key) > 256:
		return ErrInvalid.Code
	}
	if pct > 100 {
		pct = 100
	}
	h.Progress = append(h.Progress, JobReport{Pct: int(pct), Key: string(key)})
	return 0
}

func base64Encode(b []byte) string          { return base64.StdEncoding.EncodeToString(b) }
func base64Decode(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

func (h *FakeHost) deviceInfo(op string, val func() []byte, dst []byte) int32 {
	denied := h.Deny[op] || (h.FileImport && !fileImportAllowed(op)) || (h.DeviceID == "" && h.DeviceIPs == nil && h.DeviceTimezone == "")
	if denied {
		return ErrDenied.Code
	}
	return fill(dst, val())
}

func rawDeviceIDGet(dst []byte) int32 {
	h, _ := enter("device_id_get")
	defer h.mu.Unlock()
	return h.deviceInfo("device_id_get", func() []byte { return []byte(h.DeviceID) }, dst)
}

func rawDeviceLocalIPsGet(dst []byte) int32 {
	h, _ := enter("device_local_ips_get")
	defer h.mu.Unlock()
	return h.deviceInfo("device_local_ips_get", func() []byte {
		ips := h.DeviceIPs
		if ips == nil {
			ips = []string{}
		}
		b, _ := json.Marshal(ips)
		return b
	}, dst)
}

func rawDeviceTimezoneGet(dst []byte) int32 {
	h, _ := enter("device_timezone_get")
	defer h.mu.Unlock()
	return h.deviceInfo("device_timezone_get", func() []byte { return []byte(h.DeviceTimezone) }, dst)
}

func rawCustomersNames(ids, dst []byte) int32 {
	h, denied := enter("customers_names")
	defer h.mu.Unlock()
	if denied || h.Customers == nil {
		return ErrDenied.Code
	}
	if h.Calls["customers_names"] > customerCallsMax {
		return ErrQuota.Code
	}
	var in []string
	if len(ids) == 0 || json.Unmarshal(ids, &in) != nil || len(in) > CustomerNamesMax {
		return ErrInvalid.Code
	}
	out := []CustomerName{}
	seen := map[string]bool{}
	for _, id := range in {
		if !validCustomerID(id) {
			return ErrInvalid.Code
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if n, ok := h.Customers[id]; ok {
			out = append(out, CustomerName{ID: id, FirstName: n, State: "active"})
		} else {
			out = append(out, CustomerName{ID: id, State: "erased"})
		}
	}
	b, _ := json.Marshal(out)
	return fill(dst, b)
}

func rawPaymentProviderCall(provider, op, body, dst []byte) int32 {
	h, denied := enter("payment_provider_call")
	defer h.mu.Unlock()
	if denied || h.PaymentCall == nil {
		return ErrDenied.Code
	}
	if len(provider) == 0 || len(op) == 0 || len(body) > 64<<10 {
		return ErrInvalid.Code
	}
	var out json.RawMessage
	var err error
	call, p, o, b := h.PaymentCall, string(provider), string(op), bytes.Clone(body)
	h.unlocked(func() { out, err = call(p, o, b) })
	if err != nil {
		return hookCode(err)
	}
	return fill(dst, out)
}

func rawPaymentConnect(provider, op, body, dst []byte) int32 {
	h, denied := enter("payment_connect")
	defer h.mu.Unlock()
	if denied || h.ConnectCall == nil {
		return ErrDenied.Code
	}
	if len(provider) == 0 || len(op) == 0 || len(body) > 64<<10 {
		return ErrInvalid.Code
	}
	var out json.RawMessage
	var err error
	call, p, o, b := h.ConnectCall, string(provider), string(op), bytes.Clone(body)
	h.unlocked(func() { out, err = call(p, o, b) })
	if err != nil {
		return hookCode(err)
	}
	return fill(dst, out)
}

func rawDeviceCall(device, body, dst []byte) int32 {
	h, denied := enter("device_call")
	defer h.mu.Unlock()
	if denied || h.DeviceCall == nil {
		return ErrDenied.Code
	}
	var out json.RawMessage
	var err error
	call, d, b := h.DeviceCall, string(device), bytes.Clone(body)
	h.unlocked(func() { out, err = call(d, b) })
	if err != nil {
		return hookCode(err)
	}
	return fill(dst, out)
}

func rawFiscalCredentialGet(dst []byte) int32 {
	h, denied := enter("fiscal_credential_get")
	defer h.mu.Unlock()
	switch {
	case denied:
		return ErrDenied.Code
	case h.FiscalCredential == nil:
		return ErrNotFound.Code
	}
	return fill(dst, h.FiscalCredential)
}

func rawTapToPayRequest(body, dst []byte) int32 {
	h, denied := enter("tap_to_pay_request")
	defer h.mu.Unlock()
	if denied || h.TapToPay == nil {
		return ErrDenied.Code
	}
	var out json.RawMessage
	var err error
	call, b := h.TapToPay, bytes.Clone(body)
	h.unlocked(func() { out, err = call(b) })
	if err != nil {
		return hookCode(err)
	}
	return fill(dst, out)
}
