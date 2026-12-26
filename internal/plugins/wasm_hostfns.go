package plugins

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/agentaction"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/paybroker"
)

// Host functions v2 (docs: architecture/wasm-runtime.md). Guests import
// module "ut"; every capability is permission-gated per call through
// CheckPermission, so denials are audited and grants are revocable live.
//
// Buffer ABI: data-returning calls write min(len, dstCap) bytes and return
// the FULL length — a guest seeing len > cap retries with a bigger buffer.
// Negative returns: -1 not found (incl. an unknown or closed handle),
// -2 permission denied, -3 internal error (incl. a timed-out read), -4
// invalid/too large, -5 quota exceeded (ADR-0121 §3: e.g. an http:stream
// body over limits.http_body_mb; an event_publish over the per-plugin rate
// of 20/s burst 40, or dropped at the hop-3 depth limit —
// wasm_event_publish.go), -6 busy (too many open handles), -7 nothing was sent
// (http_request with report_not_sent only, see dialTrack).
const (
	hostErrNotFound = -1
	hostErrDenied   = -2
	hostErrInternal = -3
	hostErrInvalid  = -4
	hostErrQuota    = -5
	hostErrBusy     = -6
	hostErrNotSent  = -7
)

const httpResponseCap = 256 << 10 // response body cap (base64-decoded bytes)

// validationResponseCap is httpResponseCap for a host the plugin holds
// net:validation:<host> for (ut-docs#3226).
const validationResponseCap = 8 << 20 // 8 MiB — bounds a WASM guest's validation-data fetch (OCSP/CRL/TSA, PAdES trusted-list XML); real-world CRLs and EU trusted-list files run well under this, and the guest's own linear memory is capped at 64 MiB regardless

// hostState carries the calling plugin's identity into host functions via
// the per-instantiation context: one host-module registration serves every
// plugin, in parallel, without shared mutable state.
type hostState struct {
	pluginID string
	db       *sql.DB
	// httpClient is the http_request egress client (tests inject a stubbed
	// resolver/dialer); nil → defaultPluginHTTPClient.
	httpClient *http.Client
	// gateDeadline is the end of a payment authorize/refund event's deadline
	// (zero for any other event); http_request bounds each call by it so one
	// stalled call cannot eat the time the plugin needs to cancel the reader
	// (ut-docs#6439).
	gateDeadline time.Time
	// tapEntry: the dispatch is the authorize/refund event of a manifest
	// entry declaring tap: true (tap_to_pay_request is bound to it).
	tapEntry bool
	// binding is the payment dispatch core bound for this event, when it is
	// an authorize/refund gate event with one of the matching kind
	// (ut-docs#6455); bound says it is set. The payment host fns act only
	// through it.
	binding paybroker.Binding
	bound   bool
	// connectApproval: the manager who approved this ui.action.ask with their
	// PIN (G3); connectApproved says it is set. Only payment_connect reads it.
	connectApproval ConnectApproval
	connectApproved bool

	// httpCacheReq/httpCacheResp cache the most recently completed
	// hostHTTPRequest call for THIS event (ut-docs#754). WasmRuntime.HandleEvent
	// creates a fresh hostState per event/module instantiation, so the cache
	// dies with the instance — no explicit expiry, no cross-event or
	// cross-plugin leakage. See hostHTTPRequest for why this exists.
	httpCacheReq  []byte
	httpCacheResp []byte

	// streams are this event's http:stream handles (wasm_httpstream.go) —
	// per event, never process-wide; handleEvent closes them all when the
	// event returns.
	streams httpStreams
	// httpBodyLimit is the http:stream byte cap from the manifest's
	// limits.http_body_mb, resolved once per event (streamLimit).
	limitOnce     sync.Once
	httpBodyLimit int64

	// viewCalls counts this event's view_query calls (viewCallsPerEvent);
	// viewsUsed is the installed manifest's views_used, resolved once per
	// event (wasm_views.go) — it only changes on reinstall, which reloads
	// the module. viewsOK is false when no manifest could be read.
	viewCalls int
	viewsOnce sync.Once
	viewsUsed []string
	viewsOK   bool
	// recordCalls counts this event's records_*/snapshot_* calls
	// (recordCallsPerEvent); recordsForward is the installed manifest's
	// records_forward, resolved with viewsUsed (ut-docs#3697).
	recordCalls    int
	recordsForward *ManifestRecordsForward
	// cloudCalls counts this event's cloud_* calls (cloudCallsPerEvent);
	// cloudRecords is the installed manifest's cloud_records block, resolved
	// with viewsUsed (ut-docs#8637).
	cloudCalls   int
	cloudRecords *CloudRecordsBlock
	// customerCalls counts this event's customers_names calls
	// (customerCallsPerEvent, wasm_customers.go).
	customerCalls int
	// aiAgent: the installed manifest declares ai.agent (ADR-0153), so each
	// view_query also needs ai.send.<data class>. Set with viewsUsed.
	aiAgent bool

	// blobs are this event's blob:own handles (wasm_blob.go) — per event;
	// handleEvent closes them all, discarding uncommitted puts.
	blobs blobHandles
	// blobQuotaBytes is limits.storage_mb in bytes, resolved once per event
	// (blobQuota).
	blobQuotaOnce  sync.Once
	blobQuotaBytes int64
	// itemImages are this event's item_image_open handles and open count
	// (wasm_itemimage.go) — per event; handleEvent releases them all.
	itemImages itemImageHandles
	// hop is the handled event's hop count (0 = raised by core); an
	// event_publish from this instance is hop+1 (wasm_event_publish.go).
	hop int
	// publishRate is the runtime's per-plugin event_publish token bucket.
	publishRate *publishRateLimiter
	// published buffers this instance's accepted event_publish calls;
	// handleEvent flushes them to the bus only after the instance exits.
	published []Event
	// operator is the signed-in operator of a hop-0 ui ask, or of a job
	// started from one (ADR-0153 "Who is asking", askOperatorFor); nil in
	// every other context, so action_propose and an ai.agent plugin's
	// view_query are refused there. operatorLive is a job's session check
	// (nil for the ask itself); askingOperator runs it on every use.
	// operatorReadOnly (WithAskReadOnly): the operator may be read for but
	// not proposed for — the camera identify job (ut-docs#4444).
	operator         *agentaction.Operator
	operatorLive     func(context.Context) bool
	operatorReadOnly bool
	// proposeKey/proposeOut: action_propose's buffer-ABI retry cache
	// (one overflowed answer, like http_request's).
	proposeKey []byte
	proposeOut []byte
	// importRows is the import run's row buffer (wasm_import_rows.go):
	// an API-source run's (ADR-0161) or a file-rows run's (ADR-0164 §2);
	// nil outside such an ask, so import_rows_submit is refused there.
	importRows *ImportRowSink
	// fileImport: this ask is a file-rows import run, so the instance is
	// in the import sandbox — stateFrom refuses every host function but
	// FileImportHostFunctions (wasm_file_import.go).
	fileImport bool
	// jobProgress is the job_progress sink when this call is a job
	// (WithJob, wasm_job.go); nil otherwise.
	jobProgress func(pct int, key string) error
	// dbev is this event's db_* state (wasm_db.go): permission/manifest
	// resolution, last error, retry cache and import handles.
	dbev dbEvent
}

type hostStateKey struct{}

func withHostState(ctx context.Context, s *hostState) context.Context {
	return context.WithValue(ctx, hostStateKey{}, s)
}

// stateFrom is how a host function finds its caller. Inside a file-rows
// import ask (the import sandbox, ADR-0164 §2) it finds none, so every
// host function answers without acting — stateErr gives the code. Only
// FileImportHostFunctions read the state with stateFromAny.
func stateFrom(ctx context.Context) (*hostState, bool) {
	s, ok := stateFromAny(ctx)
	if !ok || s.fileImport {
		return nil, false
	}
	return s, true
}

// stateFromAny is stateFrom without the sandbox refusal: for the import
// sandbox's own host functions only (TestFileImportSandbox_OnlyAllowedFunctionsBypass).
func stateFromAny(ctx context.Context) (*hostState, bool) {
	s, ok := ctx.Value(hostStateKey{}).(*hostState)
	return s, ok && s != nil && s.db != nil
}

// stateErr is a host function's answer when stateFrom found no caller:
// denied inside the import sandbox, internal otherwise.
func stateErr(ctx context.Context) int32 {
	if s, ok := stateFromAny(ctx); ok && s.fileImport {
		return hostErrDenied
	}
	return hostErrInternal
}

// readGuest returns a VIEW into guest module memory — not a copy. A caller
// that needs the bytes to outlive this call (e.g. as a cache key) must
// clone them explicitly; the guest is free to overwrite this region before
// its own memory is next read.
func readGuest(m api.Module, ptr, length uint32) ([]byte, bool) {
	if length == 0 {
		return nil, true
	}
	return m.Memory().Read(ptr, length)
}

// writeGuest writes min(len(data), cap) into the guest buffer and returns
// the full length per the buffer ABI.
func writeGuest(m api.Module, ptr, capacity uint32, data []byte) int32 {
	n := uint32(len(data))
	if n > capacity {
		n = capacity
	}
	if n > 0 && !m.Memory().Write(ptr, data[:n]) {
		return hostErrInvalid
	}
	return int32(len(data))
}

// instantiateHostModule registers the "ut" host module on the runtime.
func instantiateHostModule(ctx context.Context, rt wazero.Runtime) error {
	_, err := rt.NewHostModuleBuilder("ut").
		NewFunctionBuilder().WithFunc(hostLogWrite).Export("log_write").
		NewFunctionBuilder().WithFunc(hostStorageGet).Export("storage_get").
		NewFunctionBuilder().WithFunc(hostStorageSet).Export("storage_set").
		NewFunctionBuilder().WithFunc(hostHTTPRequest).Export("http_request").
		NewFunctionBuilder().WithFunc(hostSettingsGet).Export("settings_get").
		NewFunctionBuilder().WithFunc(hostTCPOpen).Export("tcp_open").
		NewFunctionBuilder().WithFunc(hostTCPWrite).Export("tcp_write").
		NewFunctionBuilder().WithFunc(hostTCPRead).Export("tcp_read").
		NewFunctionBuilder().WithFunc(hostTCPClose).Export("tcp_close").
		NewFunctionBuilder().WithFunc(hostImportFileSize).Export("import_file_size").
		NewFunctionBuilder().WithFunc(hostImportFileRead).Export("import_file_read").
		NewFunctionBuilder().WithFunc(hostImportFileClose).Export("import_file_close").
		NewFunctionBuilder().WithFunc(hostImportFileOpenMember).Export("import_file_open_member").
		NewFunctionBuilder().WithFunc(hostImportRowsSubmit).Export("import_rows_submit").
		NewFunctionBuilder().WithFunc(hostUploadOpen).Export("upload_open").
		NewFunctionBuilder().WithFunc(hostUploadRead).Export("upload_read").
		NewFunctionBuilder().WithFunc(hostUploadClose).Export("upload_close").
		NewFunctionBuilder().WithFunc(hostHTTPOpen).Export("http_open").
		NewFunctionBuilder().WithFunc(hostHTTPWrite).Export("http_write").
		NewFunctionBuilder().WithFunc(hostHTTPStatus).Export("http_status").
		NewFunctionBuilder().WithFunc(hostHTTPRead).Export("http_read").
		NewFunctionBuilder().WithFunc(hostHTTPClose).Export("http_close").
		NewFunctionBuilder().WithFunc(hostViewQuery).Export("view_query").
		NewFunctionBuilder().WithFunc(hostActionPropose).Export("action_propose").
		NewFunctionBuilder().WithFunc(hostSecretSet).Export("secret_set").
		NewFunctionBuilder().WithFunc(hostBlobPutOpen).Export("blob_put_open").
		NewFunctionBuilder().WithFunc(hostBlobWrite).Export("blob_write").
		NewFunctionBuilder().WithFunc(hostBlobCommit).Export("blob_commit").
		NewFunctionBuilder().WithFunc(hostBlobGetOpen).Export("blob_get_open").
		NewFunctionBuilder().WithFunc(hostBlobRead).Export("blob_read").
		NewFunctionBuilder().WithFunc(hostBlobDelete).Export("blob_delete").
		NewFunctionBuilder().WithFunc(hostBlobList).Export("blob_list").
		NewFunctionBuilder().WithFunc(hostItemImageOpen).Export("item_image_open").
		NewFunctionBuilder().WithFunc(hostItemImageRead).Export("item_image_read").
		NewFunctionBuilder().WithFunc(hostEventPublish).Export("event_publish").
		NewFunctionBuilder().WithFunc(hostJobProgress).Export("job_progress").
		NewFunctionBuilder().WithFunc(hostDeviceIDGet).Export("device_id_get").
		NewFunctionBuilder().WithFunc(hostDeviceLocalIPsGet).Export("device_local_ips_get").
		NewFunctionBuilder().WithFunc(hostDeviceTimezoneGet).Export("device_timezone_get").
		NewFunctionBuilder().WithFunc(hostPaymentProviderCall).Export("payment_provider_call").
		NewFunctionBuilder().WithFunc(hostPaymentConnect).Export("payment_connect").
		NewFunctionBuilder().WithFunc(hostTapToPayRequest).Export("tap_to_pay_request").
		NewFunctionBuilder().WithFunc(hostDeviceCall).Export("device_call").
		NewFunctionBuilder().WithFunc(hostFiscalCredentialGet).Export("fiscal_credential_get").
		NewFunctionBuilder().WithFunc(hostDBExec).Export("db_exec").
		NewFunctionBuilder().WithFunc(hostDBQuery).Export("db_query").
		NewFunctionBuilder().WithFunc(hostDBError).Export("db_error").
		NewFunctionBuilder().WithFunc(hostDBOpenImport).Export("db_open_import").
		NewFunctionBuilder().WithFunc(hostDBQueryH).Export("db_query_h").
		NewFunctionBuilder().WithFunc(hostRecordsForward).Export("records_forward").
		NewFunctionBuilder().WithFunc(hostRecordsRole).Export("records_role").
		NewFunctionBuilder().WithFunc(hostRecordsStatus).Export("records_status").
		NewFunctionBuilder().WithFunc(hostSnapshotSet).Export("snapshot_set").
		NewFunctionBuilder().WithFunc(hostSnapshotGet).Export("snapshot_get").
		NewFunctionBuilder().WithFunc(hostCustomersNames).Export("customers_names").
		NewFunctionBuilder().WithFunc(hostCloudSnapshotPut).Export("cloud_snapshot_put").
		NewFunctionBuilder().WithFunc(hostCloudRecordsStatus).Export("cloud_records_status").
		Instantiate(ctx)
	return err
}

// hostSettingsGet lets a plugin read one of its OWN declared settings (the
// values a manager enters in the plugin settings editor). This is what makes
// configurable WASM plugins possible — e.g. an ERP connector reading its
// endpoint URL and auth token (ADR-0014). Own-settings only; no cross-plugin
// access, no extra permission. Returns the plain string value; hostErrNotFound
// when the key isn't set.
func hostSettingsGet(ctx context.Context, m api.Module, keyPtr, keyLen, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	key, ok := readGuest(m, keyPtr, keyLen)
	if !ok || len(key) == 0 {
		return hostErrInvalid
	}
	val, found, err := data.NewPluginRepo(s.db).GetPluginSetting(ctx, s.pluginID, string(key))
	if err != nil {
		return hostErrInternal
	}
	if !found {
		return hostErrNotFound
	}
	// Settings are stored as JSON; unwrap a JSON string so the plugin gets the
	// plain value ("http://host" not "\"http://host\""). Non-string JSON
	// (numbers, objects) is passed through raw.
	out := []byte(val)
	var str string
	if json.Unmarshal(out, &str) == nil {
		out = []byte(str)
	}
	return writeGuest(m, dstPtr, dstCap, out)
}

func hostLogWrite(ctx context.Context, m api.Module, ptr, length uint32) {
	s, ok := stateFromAny(ctx)
	if !ok {
		return
	}
	msg, ok := readGuest(m, ptr, length)
	if !ok {
		return
	}
	logging.L().Infof("[wasm:%s] %s", s.pluginID, strings.TrimSpace(string(msg)))
}

func hostStorageGet(ctx context.Context, m api.Module, keyPtr, keyLen, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	key, ok := readGuest(m, keyPtr, keyLen)
	if !ok || len(key) == 0 {
		return hostErrInvalid
	}
	if err := CheckPermission(ctx, s.db, s.pluginID, "storage"); err != nil {
		return hostErrDenied
	}
	val, err := data.NewPluginRepo(s.db).StorageGet(ctx, s.pluginID, string(key))
	switch {
	case errors.Is(err, data.ErrStorageNotFound):
		return hostErrNotFound
	case err != nil:
		return hostErrInternal
	}
	return writeGuest(m, dstPtr, dstCap, val)
}

func hostStorageSet(ctx context.Context, m api.Module, keyPtr, keyLen, valPtr, valLen uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	key, kok := readGuest(m, keyPtr, keyLen)
	val, vok := readGuest(m, valPtr, valLen)
	if !kok || !vok || len(key) == 0 {
		return hostErrInvalid
	}
	if err := CheckPermission(ctx, s.db, s.pluginID, "storage"); err != nil {
		return hostErrDenied
	}
	err := data.NewPluginRepo(s.db).StorageSet(ctx, s.pluginID, string(key), val)
	switch {
	case errors.Is(err, data.ErrStorageTooLarge):
		return hostErrInvalid
	case err != nil:
		return hostErrInternal
	}
	return 0
}

// hostHTTPRequest performs one outbound HTTP call for the plugin. The URL's
// hostname must be covered by a granted `net:<host>` permission; https only,
// except plain http to localhost (dev/Ollama), and — with http:lan
// (ADR-0121 §2, ut-docs#3156) — plain http to an exactly granted or
// endpoint-setting host on a non-public address (admitHTTPHop). A host named by a
// net:validation:<host> grant (ut-docs#3226) may also be fetched over plain
// http, with validationResponseCap instead of httpResponseCap, and is always
// public-only: it must resolve to a public address, whatever other net:
// grant the plugin holds for it. Runs under the module's event deadline.
//
// Buffer-ABI retry cache (ut-docs#754): per the module's buffer ABI, a
// guest that undersizes dstCap gets back the FULL response length and is
// expected to "call again with a bigger buffer" — passing the identical
// request bytes. Every other buffer-ABI call re-derives its answer
// idempotently on retry (a SQLite read, a file/socket cursor guarded by
// #614's pre-read bounds check); this one does not — without a cache, the
// retry would re-issue the LIVE HTTP request. Harmless for an idempotent
// GET, but a real duplicate side effect for a payment/ERP-connector plugin
// POSTing a charge or order with an undersized response buffer.
//
// The cache is deliberately narrow — populated ONLY when this call's own
// response overflowed the guest's dstCap (the one case the buffer ABI
// itself says "call again"), and cleared the moment a hit is served into a
// buffer big enough to hold the whole thing. Caching every successful call
// unconditionally was tried and rejected during review: it silently
// collapsed two genuinely separate, adequately-buffered calls with
// byte-identical request bytes (a poll loop, a deliberate duplicate
// submission) into one, which is a worse bug than the one this fix exists
// to close. A failed call is never cached at all — retrying a real failure
// is supposed to hit the network again.
func hostHTTPRequest(ctx context.Context, m api.Module, reqPtr, reqLen, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	if httpEgressDemoDenied(s) {
		return hostErrDenied
	}
	raw, ok := readGuest(m, reqPtr, reqLen)
	if !ok {
		return hostErrInvalid
	}
	if s.httpCacheResp != nil && bytes.Equal(s.httpCacheReq, raw) {
		resp := s.httpCacheResp
		if dstCap >= uint32(len(resp)) {
			// This call's buffer is big enough for the whole cached
			// response — the buffer-ABI retry this cache exists for is
			// now complete. Clear it so a LATER call with the same
			// request bytes (not part of this retry) is treated as a
			// fresh, real request instead of silently reusing a stale
			// answer.
			s.httpCacheReq = nil
			s.httpCacheResp = nil
		}
		return writeGuest(m, dstPtr, dstCap, resp)
	}
	var req struct {
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		BodyB64 string            `json:"body_b64"`
		// ReportNotSent: the plugin knows hostErrNotSent and wants it.
		ReportNotSent bool `json:"report_not_sent"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return hostErrInvalid
	}
	u, grants, code := admitHTTPRequest(ctx, s, req.URL)
	if code != 0 {
		return code
	}
	ctx = withEgressGrants(ctx, grants)
	body, err := base64.StdEncoding.DecodeString(req.BodyB64)
	if err != nil {
		return hostErrInvalid
	}
	if req.Method == "" {
		req.Method = http.MethodGet
	}
	if d, ok := gateRequestTimeout(s.gateDeadline, time.Now()); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	ctx, track := withDialTrack(ctx)
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, u.String(), bytes.NewReader(body))
	if err != nil {
		return hostErrInvalid
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	httpReq.Header.Set("User-Agent", "UniversalTill-plugin/"+s.pluginID)
	client := s.httpClient
	if client == nil {
		client = defaultPluginHTTPClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if errors.Is(err, errEgressDenied) {
			logEgressDenied(s.pluginID, err)
			return hostErrDenied
		}
		// *url.Error's message embeds the full URL (query strings can hold
		// tokens) — log the host and the underlying cause only.
		cause := err
		var ue *url.Error
		if errors.As(err, &ue) {
			cause = ue.Err
		}
		logging.L().Infof("[wasm:%s] http %s %s failed: %v", s.pluginID, req.Method, u.Hostname(), cause)
		if req.ReportNotSent && track.notSent(err) {
			return hostErrNotSent
		}
		return hostErrInternal
	}
	defer resp.Body.Close()
	respBody, err := readHTTPResponseBody(resp, grants)
	if err != nil {
		return hostErrInternal
	}
	headers := map[string]string{}
	for k := range resp.Header {
		headers[k] = resp.Header.Get(k)
	}
	out, err := json.Marshal(map[string]any{
		"status":   resp.StatusCode,
		"headers":  headers,
		"body_b64": base64.StdEncoding.EncodeToString(respBody),
	})
	if err != nil {
		return hostErrInternal
	}
	if uint32(len(out)) > dstCap {
		// Only cache the overflow case — this call's own buffer didn't fit
		// the response, so per the buffer ABI the guest WILL call again
		// with a bigger buffer, passing the identical request bytes.
		// Key is a COPY of raw: raw is a live view into guest linear
		// memory (readGuest → m.Memory().Read, no copy), which the guest
		// is free to overwrite/reuse before its retry call — holding onto
		// it uncopied would compare against whatever later lands at that
		// address instead of the original request bytes.
		s.httpCacheReq = bytes.Clone(raw)
		s.httpCacheResp = out
	}
	return writeGuest(m, dstPtr, dstCap, out)
}

// httpEgressDemoDenied: the public demo till has no outbound network
// (ADR-0113 §1.6) — every http egress is permission denied, whatever the
// plugin was granted.
func httpEgressDemoDenied(s *hostState) bool {
	if netaccess.Demo() {
		logging.L().Infof("[wasm:%s] http egress denied: demo mode (ADR-0113)", s.pluginID)
		return true
	}
	return false
}

// admitHTTPRequest is the precheck http_request and http_open share: the URL
// must parse with a host, and its first hop must pass admitHTTPHop (scheme
// rule + name check: net:<host>, net:@setting, net:*, net:validation:,
// http:lan). It returns the URL and the request chain's egressGrants seeded
// with that hop's decision — the dialer enforces the IP rule against them,
// redirects add theirs (checkPluginRedirect) — or a hostErr* code, already
// logged.
//
// Configurable connectors (ERP webhooks, ADR-0014) that don't know their
// target host until install-time settings declare net:* (review-gated) or a
// setting-bound grant. net:* reaches PUBLIC addresses only; a LAN/loopback
// target needs the exact grant — enforced at dial time against the resolved
// IP, redirects included (wasm_egress.go, ut-docs#2891). A validation grant
// passes the name check on its own and is never exact, even alongside
// net:<host> for the same host (ut-docs#3226).
func admitHTTPRequest(ctx context.Context, s *hostState, rawURL string) (*url.URL, *egressGrants, int32) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return nil, nil, hostErrInvalid
	}
	d, code, err := admitHTTPHop(ctx, s, u)
	switch {
	case code == hostErrInvalid:
		logging.L().Infof("[wasm:%s] http egress denied: host %s: scheme %s (https only; plain http only to loopback, a net:validation: host, or an exactly granted LAN host under http:lan)", s.pluginID, u.Hostname(), u.Scheme)
		return nil, nil, code
	case code != 0:
		logEgressDenied(s.pluginID, err)
		return nil, nil, code
	}
	grants := &egressGrants{exact: map[string]bool{}}
	grants.record(u.Hostname(), d)
	return u, grants, 0
}

// readHTTPResponseBody reads resp's body up to the response cap and no
// further: validationResponseCap when the host that actually answered (the
// last redirect hop, resp.Request) is one the chain approved through a
// net:validation: grant (ut-docs#3226), httpResponseCap otherwise.
func readHTTPResponseBody(resp *http.Response, grants *egressGrants) ([]byte, error) {
	limit := int64(httpResponseCap)
	if resp.Request != nil && resp.Request.URL != nil && grants.isValidation(resp.Request.URL.Hostname()) {
		limit = validationResponseCap
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// hostAllowedScheme: https anywhere the permission allows; plain http only
// (http:lan aside — admitHTTPHop) to loopback (a self-hosted Ollama or dev service on the till itself) —
// except that allowPlainPublicHTTP (the host is named by a granted
// net:validation:<host>, ut-docs#3226) allows plain http to that host too.
// That host is public-only at dial time (admitHTTPHop never makes it
// exact), so plain http never reaches a non-public address through this
// exception.
func hostAllowedScheme(u *url.URL, allowPlainPublicHTTP bool) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		if allowPlainPublicHTTP {
			return true
		}
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	default:
		return false
	}
}

// logEgressDenied logs a refused request at Info: plugin id, host, reason —
// never the URL or body.
func logEgressDenied(pluginID string, err error) {
	var de *egressDeniedError
	if errors.As(err, &de) {
		logging.L().Infof("[wasm:%s] %s", pluginID, de.Error())
		return
	}
	logging.L().Infof("[wasm:%s] plugin egress denied", pluginID)
}

// pluginHasNetPermission reports whether any granted permission is net:*,
// which widens the module's event deadline for network round-trips.
func pluginHasNetPermission(ctx context.Context, db *sql.DB, pluginID string) (bool, error) {
	perms, err := grantedPermissions(ctx, db, pluginID)
	if err != nil {
		return false, err
	}
	for _, p := range perms {
		if p != BrokerNetPermission && strings.HasPrefix(p, "net:") {
			return true, nil
		}
	}
	return false, nil
}

// gateCancelReserve is the slice of a payment gate's deadline kept back for
// the plugin's cancel call: an http_request that would run into it is cut
// short, so the guest regains control with time left to cancel the reader.
const gateCancelReserve = 5 * time.Second

// gateRequestTimeout bounds one http_request inside a payment gate event:
// the time left minus gateCancelReserve, or — once inside the reserve — all
// that is left (that call is the cancel). ok is false outside a gate event.
func gateRequestTimeout(deadline, now time.Time) (time.Duration, bool) {
	if deadline.IsZero() {
		return 0, false
	}
	left := deadline.Sub(now)
	if left > gateCancelReserve {
		return left - gateCancelReserve, true
	}
	if left < time.Millisecond {
		left = time.Millisecond
	}
	return left, true
}
