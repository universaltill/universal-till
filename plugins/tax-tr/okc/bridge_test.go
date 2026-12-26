package okc_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/plugins/tax-tr/okc"
	"github.com/universaltill/universal-till/plugins/tax-tr/okc/sim"
)

// netTransport is the host-side Transport: a real loopback socket with the
// same connect/read deadlines the wasm adapter applies.
type netTransport struct{ readTimeout time.Duration }

func (n netTransport) Dial(host string, port int, connectTimeoutMs int) (io.ReadWriteCloser, error) {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", host, port), time.Duration(connectTimeoutMs)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	rt := n.readTimeout
	if rt == 0 {
		rt = 2 * time.Second
	}
	_ = conn.SetReadDeadline(time.Now().Add(rt))
	return conn, nil
}

func startSim(t *testing.T, opts sim.Options) *sim.Server {
	t.Helper()
	s, err := sim.Start("127.0.0.1:0", opts)
	if err != nil {
		t.Fatalf("start sim: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func sale(lines int) okc.SaleRequest {
	req := okc.SaleRequest{RequestID: "ev-1", Currency: "TRY", Amount: 3000, Total: 3000, TaxInclusive: true}
	for i := 0; i < lines; i++ {
		req.Lines = append(req.Lines, okc.Line{Name: "Çay", Qty: 1, UnitPrice: 1500, TaxRateBP: 1000})
	}
	return req
}

func TestBridgeSale_PrintsAndReturnsEvidence(t *testing.T) {
	s := startSim(t, sim.Options{Serial: "AV12345", Maker: "beko", ZNo: 3})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})

	ev, err := d.Sale(sale(2))
	if err != nil {
		t.Fatalf("Sale: %v", err)
	}
	if ev.Kind != "okc" || ev.Serial != "AV12345" || ev.Maker != "beko" || ev.ReceiptNo != "0000001" || ev.ReceiptKind != "mali_fis" || ev.ZNo != 3 || ev.IssuedAt == "" {
		t.Fatalf("evidence = %+v", ev)
	}
	log := s.Log()
	if len(log) != 1 || log[0].Op != "sale" || log[0].Amount != 3000 || log[0].Lines != 2 {
		t.Fatalf("device log = %+v", log)
	}
}

// A retried authorize (same request_id) must not print twice.
func TestBridgeSale_IdempotentOnRequestID(t *testing.T) {
	s := startSim(t, sim.Options{})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	first, err := d.Sale(sale(1))
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.Sale(sale(1))
	if err != nil {
		t.Fatal(err)
	}
	if first.ReceiptNo != second.ReceiptNo {
		t.Fatalf("retry printed a new receipt: %s then %s", first.ReceiptNo, second.ReceiptNo)
	}
	if n := len(s.Log()); n != 1 {
		t.Fatalf("device printed %d receipts, want 1", n)
	}
}

// A sale refused without "final": true may still have printed: unclear, so
// the till keeps the sale locked instead of freeing it (review 2026-12-25).
func TestBridgeSale_PlainFalseIsUnclear(t *testing.T) {
	s := startSim(t, sim.Options{RawAnswer: `{"ok":false,"error":"device busy, still printing"}`})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	_, err := d.Sale(sale(1))
	if !errors.Is(err, okc.ErrUnclearAnswer) || errors.Is(err, okc.ErrDeviceDeclined) {
		t.Fatalf("err = %v, want ErrUnclearAnswer only", err)
	}
	if code := decodeCode(t, okc.SaleRefusal(err)); code != "outcome_unknown" {
		t.Fatalf("sale code = %s, want outcome_unknown", code)
	}
}

func TestBridgeSale_DeclinedByDevice(t *testing.T) {
	s := startSim(t, sim.Options{DeclineAll: true})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	_, err := d.Sale(sale(1))
	if !errors.Is(err, okc.ErrDeviceDeclined) {
		t.Fatalf("err = %v, want ErrDeviceDeclined", err)
	}
	if n := len(s.Log()); n != 0 {
		t.Fatalf("declined sale printed %d receipts", n)
	}
}

func TestBridgeSale_SplitTenderRefusedBeforeDial(t *testing.T) {
	// No device at all: the refusal must come from the driver, not the wire.
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: 1})
	req := sale(1)
	req.Amount = 1000 // of a 3000 total
	if _, err := d.Sale(req); !errors.Is(err, okc.ErrSplitTender) {
		t.Fatalf("err = %v, want ErrSplitTender", err)
	}
}

func TestBridgeSale_Unreachable(t *testing.T) {
	// Port 1 on loopback is refused at once; a closed ephemeral port can be
	// reused by a later listener in the same binary (ut-docs#5080).
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: 1, ConnectTimeoutMs: 500})
	if _, err := d.Sale(sale(1)); !errors.Is(err, okc.ErrDeviceUnreachable) {
		t.Fatalf("err = %v, want ErrDeviceUnreachable", err)
	}
}

func TestBridgeSale_SilentDeviceTimesOut(t *testing.T) {
	s := startSim(t, sim.Options{Silent: true})
	d := okc.NewBridgeDriver(netTransport{readTimeout: 300 * time.Millisecond}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	start := time.Now()
	_, err := d.Sale(sale(1))
	if !errors.Is(err, okc.ErrDeviceUnreachable) {
		t.Fatalf("err = %v, want ErrDeviceUnreachable", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("silent device blocked for %s", time.Since(start))
	}
}

// rawServer starts a one-shot TCP listener that accepts exactly one
// connection and writes raw verbatim (newline-terminated) as its answer,
// simulating a bridge sending a specific wire payload — including one no
// real device would send, like a wrong-typed field.
func rawServer(t *testing.T, raw string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Write([]byte(raw + "\n"))
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// A maker bridge that answers with a wrong-typed field (receipt_no as a
// JSON number instead of a string — a plausible integration mistake) has
// still answered: that must not fold into the generic "unreachable" bucket,
// the one decline path an operator is trained to just retry (ut-docs#1782).
func TestBridgeSale_MalformedField(t *testing.T) {
	port := rawServer(t, `{"ok":true,"receipt_no":42,"serial":"SIM-0001","maker":"sim"}`)
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: port})
	_, err := d.Sale(sale(1))
	if !errors.Is(err, okc.ErrMalformedResponse) {
		t.Fatalf("err = %v, want ErrMalformedResponse", err)
	}
	if errors.Is(err, okc.ErrDeviceUnreachable) {
		t.Fatalf("err = %v must NOT also be ErrDeviceUnreachable — that's the class this card splits it out of", err)
	}
	if !strings.Contains(err.Error(), "receipt_no") {
		t.Fatalf("err = %v, want it to name the offending field", err)
	}
}

// Genuinely non-JSON bytes are NOT this card's scope and must still surface
// as ErrDeviceUnreachable — a regression guard for the branch this card
// splits in two.
func TestBridgeSale_GarbageAnswerStillUnreachable(t *testing.T) {
	port := rawServer(t, `not json at all`)
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: port})
	if _, err := d.Sale(sale(1)); !errors.Is(err, okc.ErrDeviceUnreachable) {
		t.Fatalf("err = %v, want ErrDeviceUnreachable", err)
	}
}

// A device that says {"ok":true} but gives no usable receipt number must
// be treated exactly like a decline — no receipt, no sale (ut-docs#1763).
func TestBridgeSale_RefusedWhenReceiptNoEmpty(t *testing.T) {
	empty := ""
	s := startSim(t, sim.Options{ReceiptNoOverride: &empty})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	if _, err := d.Sale(sale(1)); !errors.Is(err, okc.ErrNoReceipt) {
		t.Fatalf("err = %v, want ErrNoReceipt", err)
	}
	if n := len(s.Log()); n != 0 {
		t.Fatalf("a receiptless answer must not count as printed, got %d", n)
	}
}

// Whitespace-only is just as unusable as empty — trimmed, not just
// string-equal-to-"".
func TestBridgeSale_RefusedWhenReceiptNoWhitespace(t *testing.T) {
	whitespace := "   "
	s := startSim(t, sim.Options{ReceiptNoOverride: &whitespace})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	if _, err := d.Sale(sale(1)); !errors.Is(err, okc.ErrNoReceipt) {
		t.Fatalf("err = %v, want ErrNoReceipt", err)
	}
}

// A zero-width space (U+200B, Unicode category Cf) is just as unusable as
// ASCII whitespace, but unicode.IsSpace/strings.TrimSpace do not strip it —
// so this must be rejected by a check that also strips Cf (ut-docs#1781).
func TestBridgeSale_RefusedWhenReceiptNoZeroWidthSpace(t *testing.T) {
	zeroWidth := "\u200b\u200b"
	s := startSim(t, sim.Options{ReceiptNoOverride: &zeroWidth})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	if _, err := d.Sale(sale(1)); !errors.Is(err, okc.ErrNoReceipt) {
		t.Fatalf("err = %v, want ErrNoReceipt", err)
	}
}

// Same invariant on the refund leg.
func TestBridgeRefund_RefusedWhenReceiptNoEmpty(t *testing.T) {
	empty := ""
	s := startSim(t, sim.Options{ReceiptNoOverride: &empty})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	if _, err := d.Refund(okc.RefundRequest{RequestID: "r-1", Amount: 1500, OriginalReceipt: "0000001"}); !errors.Is(err, okc.ErrNoReceipt) {
		t.Fatalf("err = %v, want ErrNoReceipt", err)
	}
}

// ut-docs#1762: models the real failure -- the device is genuinely slow (a
// real chip-and-PIN tender), the till's first attempt gives up before the
// device answers, and a retry with the SAME request id must get the
// original result rather than a second mali fiş. The device already
// records the sale (sim.go's handle() runs before its artificial Delay),
// so the first attempt's timeout does not mean nothing happened -- it
// means our side stopped waiting too early, exactly like the old 10s
// WASM-runtime ceiling this card also widens.
func TestBridgeSale_SlowFirstAttemptThenRetryPrintsOnce(t *testing.T) {
	delay := 300 * time.Millisecond
	s := startSim(t, sim.Options{Delay: delay})

	// First attempt: a deadline shorter than the device's real answer time
	// (modelling the old, too-tight ceiling) gives up before the device
	// responds.
	first := okc.NewBridgeDriver(netTransport{readTimeout: 50 * time.Millisecond}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	if _, err := first.Sale(sale(1)); !errors.Is(err, okc.ErrDeviceUnreachable) {
		t.Fatalf("first attempt err = %v, want ErrDeviceUnreachable (simulated give-up)", err)
	}

	// Retry with the SAME request id (sale(1) always uses "ev-1") and a
	// deadline generous enough for the device's real response time -- what
	// this card's timeout widening is for.
	retry := okc.NewBridgeDriver(netTransport{readTimeout: 2 * time.Second}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	second, err := retry.Sale(sale(1))
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if second.ReceiptNo != "0000001" {
		t.Fatalf("retry evidence = %+v, want the original receipt returned again", second)
	}
	if n := len(s.Log()); n != 1 {
		t.Fatalf("device printed %d receipts for one retried tender attempt, want 1", n)
	}
}

func TestBridgeRefundStatusZClose(t *testing.T) {
	s := startSim(t, sim.Options{ZNo: 9})
	d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
	if _, err := d.Sale(sale(1)); err != nil {
		t.Fatal(err)
	}
	ev, err := d.Refund(okc.RefundRequest{RequestID: "r-1", Amount: 1500, OriginalReceipt: "0000001"})
	if err != nil || ev.ReceiptKind != "iade_fisi" || ev.ReceiptNo != "0000002" {
		t.Fatalf("refund: ev=%+v err=%v", ev, err)
	}
	st, err := d.Status()
	if err != nil || !st.Online || st.ZNo != 9 || st.ReceiptsToday != 2 {
		t.Fatalf("status: %+v err=%v", st, err)
	}
	z, err := d.ZClose()
	if err != nil || z != 10 {
		t.Fatalf("z close: %d err=%v", z, err)
	}
	st, _ = d.Status()
	if st.ReceiptsToday != 0 {
		t.Fatalf("receipts_today after Z = %d", st.ReceiptsToday)
	}
}

func TestNewDriver(t *testing.T) {
	for _, name := range okc.DriverNames {
		d, err := okc.NewDriver(netTransport{}, okc.Config{Driver: name})
		if err != nil || d == nil {
			t.Fatalf("driver %q: %v", name, err)
		}
		if name == "bridge" {
			continue
		}
		// Maker scaffolds fail closed, loudly, until filled in.
		if _, err := d.Sale(okc.SaleRequest{Amount: 1, Total: 1}); !errors.Is(err, okc.ErrDriverNotImplemented) {
			t.Fatalf("%s Sale err = %v, want ErrDriverNotImplemented", name, err)
		}
	}
	if _, err := okc.NewDriver(netTransport{}, okc.Config{Driver: "beko-magic"}); !errors.Is(err, okc.ErrUnknownDriver) || !strings.Contains(err.Error(), "bridge") {
		t.Fatalf("unknown driver err = %v", err)
	}
}

// TestNewDriver_GMP3Retired proves a till whose settings still say "gmp3"
// (GMP-3 v5.0 §3.3 forbids a from-spec driver — ADR-0102 Decision 4) fails
// closed the same way any other unrecognized okc.driver value does, with a
// message naming the drivers that do exist, rather than silently resolving
// to a scaffold that always errors on Sale/Refund.
func TestNewDriver_GMP3Retired(t *testing.T) {
	_, err := okc.NewDriver(netTransport{}, okc.Config{Driver: "gmp3"})
	if !errors.Is(err, okc.ErrUnknownDriver) {
		t.Fatalf("gmp3 driver err = %v, want ErrUnknownDriver", err)
	}
	for _, known := range []string{"bridge", "hugin-pclink", "pavo-rest", "token-x"} {
		if !strings.Contains(err.Error(), known) {
			t.Fatalf("unknown driver err = %q, want it to name %q as a known driver", err.Error(), known)
		}
	}
}

// TestDriverNames_NoGMP3 pins DriverNames' exact membership: no "gmp3" (the
// scaffold ADR-0102 retired), and the four remaining drivers all present.
func TestDriverNames_NoGMP3(t *testing.T) {
	want := map[string]bool{"bridge": true, "hugin-pclink": true, "pavo-rest": true, "token-x": true}
	got := map[string]bool{}
	for _, n := range okc.DriverNames {
		got[n] = true
	}
	if got["gmp3"] {
		t.Fatalf("DriverNames = %v, must not contain %q", okc.DriverNames, "gmp3")
	}
	for n := range want {
		if !got[n] {
			t.Fatalf("DriverNames = %v, missing %q", okc.DriverNames, n)
		}
	}
	if len(okc.DriverNames) != len(want) {
		t.Fatalf("DriverNames = %v, want exactly %v", okc.DriverNames, want)
	}
}

func TestConfigNormalize(t *testing.T) {
	c := okc.Config{}.Normalize()
	if c.Driver != "bridge" || c.Host != "127.0.0.1" || c.Port != 4711 || c.ConnectTimeoutMs != 3000 || c.ReadTimeoutMs != 25000 {
		t.Fatalf("defaults: %+v", c)
	}
	c = okc.Config{Port: 70000}.Normalize()
	if c.Port != 4711 {
		t.Fatalf("out-of-range port kept: %d", c.Port)
	}
}

// Only "ok": false together with "final": true is the device saying no for
// certain (review 2026-12-25). Any other answer that is not a success is an
// unclear answer, whatever language its error text is in: the device may still
// print or pay back.
func TestBridgeRefund_OnlyAFinalFalseIsARefusal(t *testing.T) {
	for raw, declined := range map[string]bool{
		`{"ok":false,"final":true,"error":"paper out"}`:      true,
		`{"ok":false,"final":true}`:                          true,
		`{"ok":false,"error":"paper out"}`:                   false,
		`{"ok":false}`:                                       false,
		`{"ok":false,"final":false,"error":"paper out"}`:     false,
		`{"ok":false,"final":"true"}`:                        false,
		`{"ok":false,"error":"zaman aşımı"}`:                 false,
		`{"ok":false,"error":"device busy, still printing"}`: false,
		`{"ok":false,"error":"pending"}`:                     false,
		`{}`:                                                 false,
		`null`:                                               false,
		`{"ok":null}`:                                        false,
		`{"status":"printed","receipt_no":"17"}`:             false,
		`{"ok":false,"error":"timeout waiting for device"}`:  false,
	} {
		s := startSim(t, sim.Options{RawAnswer: raw})
		d := okc.NewBridgeDriver(netTransport{}, okc.Config{Host: "127.0.0.1", Port: s.Port()})
		_, err := d.Refund(okc.RefundRequest{RequestID: "r1", Currency: "TRY", Amount: 100, OriginalSaleID: "s1", OriginalReceipt: "1"})
		if err == nil {
			t.Errorf("%s: no error", raw)
			continue
		}
		if got := errors.Is(err, okc.ErrDeviceDeclined); got != declined {
			t.Errorf("%s: declined = %v (%v), want %v", raw, got, err, declined)
		}
		code := decodeCode(t, okc.RefundRefusal(err))
		want := "outcome_unknown"
		if declined {
			want = "refund_denied"
		}
		if code != want {
			t.Errorf("%s: code = %s, want %s", raw, code, want)
		}
	}
}

func decodeCode(t *testing.T, b []byte) string {
	t.Helper()
	var v struct {
		DeclineCode string `json:"decline_code"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v.DeclineCode
}
