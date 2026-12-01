package fleetlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/universaltill/universal-till/internal/lantls"
)

// wsConn adapts a coder/websocket connection to Conn — the one file that
// knows the transport (ADR-0114 §2: a move to SSE+POST or the cloud
// transport replaces this, not the semantics).
type wsConn struct {
	c       *websocket.Conn
	dialled bool // this side dialled (an additional till)
	// pin is the pin verified on this connection's TLS handshake when this
	// side dialled it ("" = plain HTTP).
	pin string
}

// VerifiedPin is the pin of the certificate this connection's dialler
// verified ("" over plain HTTP).
func (w wsConn) VerifiedPin() string { return w.pin }

// connVerifiedPin is conn's verified pin, "" for a Conn without one.
func connVerifiedPin(conn Conn) string {
	if v, ok := conn.(interface{ VerifiedPin() string }); ok {
		return v.VerifiedPin()
	}
	return ""
}

// verifiedPinOf is the pin of the certificate the upgrade's TLS handshake
// presented — only ever accepted by the pinned peer transport when it
// matched a held pin — or "" over plain HTTP.
func verifiedPinOf(resp *http.Response) string {
	if resp == nil || resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return ""
	}
	return lantls.PinOf(resp.TLS.PeerCertificates[0])
}

var errNonText = errors.New("fleetlink: non-text frame")

func (w wsConn) Read(ctx context.Context) ([]byte, error) {
	typ, b, err := w.c.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageText {
		return nil, errNonText
	}
	return b, nil
}

func (w wsConn) Write(ctx context.Context, msg []byte) error {
	return w.c.Write(ctx, websocket.MessageText, msg)
}

func (w wsConn) Close(code CloseCode, reason string) {
	if code == CloseSlow || code == closeAfterBye || code == CloseShutdown || (code == CloseGone && w.dialled) {
		// The peer is not reading (slow), already leaving (its bye), or was
		// just told we are (our bye): a close handshake would only hold
		// shutdown or a goroutine up to 5 s waiting on it. A dialling till
		// also skips it for a silent main till (gone): it wants to redial
		// now, not after a handshake nobody will answer.
		_ = w.c.CloseNow()
		return
	}
	_ = w.c.Close(websocket.StatusCode(code), reason)
}

// CloseNow drops the connection without the close handshake (which can wait
// up to 5 s on a peer that never answers and ignores any ctx).
func (w wsConn) CloseNow() { _ = w.c.CloseNow() }

// DialError is a link upgrade the main till refused with an HTTP status
// (the request reached it, so this is not a transport failure).
type DialError struct {
	Status     int
	RetryAfter time.Duration // from Retry-After on a 503; 0 when absent
	// Code is the refusal's machine reason from a JSON error body
	// ({"error":{"code":"…"}}, ut-cloud's writeAPIError envelope — e.g.
	// not_main_till, tier_periodic on the cloud link); "" when the body
	// has none. Informational only: never trusted for anything but a
	// status label.
	Code string
}

func (e *DialError) Error() string {
	return fmt.Sprintf("fleetlink: link refused: HTTP %d", e.Status)
}

// dial opens the replica side of a link: the bearer rides in the
// Authorization header of the upgrade request, never in the URL. ctx
// bounds the handshake only.
func dial(ctx context.Context, url, bearer string, readLimit int64) (Conn, error) {
	return dialWith(ctx, url, lantls.NewPeerClient(0),
		http.Header{"Authorization": {"Bearer " + bearer}}, readLimit)
}

// dialWith opens a link with hdr on the upgrade request. It never mutates
// hc: it takes a shallow copy with Timeout = 0 (the handshake is bounded by
// ctx; coder/websocket must not see a client deadline on the hijacked conn)
// and CheckRedirect = http.ErrUseLastResponse (credentials never follow a
// redirect, not even a same-host one). A refused upgrade is a *DialError.
func dialWith(ctx context.Context, url string, hc *http.Client, hdr http.Header, readLimit int64) (Conn, error) {
	cp := *hc
	cp.Timeout = 0
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient:      &cp,
		HTTPHeader:      hdr,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			de := &DialError{Status: resp.StatusCode}
			if s, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil && s > 0 {
				de.RetryAfter = time.Duration(min(s, 3600)) * time.Second
			}
			de.Code = refusalCode(resp)
			return nil, de
		}
		return nil, err
	}
	c.SetReadLimit(readLimit)
	return wsConn{c: c, dialled: true, pin: verifiedPinOf(resp)}, nil
}

// maxRefusalCode bounds DialError.Code: a code is a short identifier.
const maxRefusalCode = 64

// refusalCode reads a refused upgrade's JSON error code. The websocket
// library has already buffered at most 1 KiB of the body; a missing,
// non-JSON or oversized code yields "".
func refusalCode(resp *http.Response) string {
	if resp.Body == nil {
		return ""
	}
	var body struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body) != nil || body.Error == nil {
		return ""
	}
	if c := body.Error.Code; len(c) <= maxRefusalCode {
		return c
	}
	return ""
}

// remoteCloseCode is the close code the other side sent, or 0 when the
// connection ended without a close frame.
func remoteCloseCode(err error) CloseCode {
	if s := websocket.CloseStatus(err); s != -1 {
		return CloseCode(s)
	}
	return 0
}
