package pages

import (
	"context"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// fakeReceiptPrinter answers the paper question and counts printed jobs.
type fakeReceiptPrinter struct {
	noPaper atomic.Bool
	jobs    atomic.Int32
}

func startFakeReceiptPrinter(t *testing.T) (*fakeReceiptPrinter, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &fakeReceiptPrinter{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				ask := make([]byte, 3)
				if _, err := io.ReadFull(c, ask); err != nil {
					return
				}
				if string(ask) == "\x10\x04\x04" {
					answer := byte(0x12)
					if p.noPaper.Load() {
						answer = 0x72
					}
					_, _ = c.Write([]byte{answer})
					return
				}
				_, _ = io.Copy(io.Discard, c)
				p.jobs.Add(1)
			}()
		}
	}()
	return p, ln.Addr().String()
}

var kioskTicketRe = regexp.MustCompile(`/api/self-order/receipt/[0-9a-f]{32}`)

// The kiosk's Print receipt: only for the order just paid, one copy, and the
// customer is told when the printer has no paper.
func TestKioskReceipt(t *testing.T) {
	old := kioskPaperSettle
	kioskPaperSettle = 0
	t.Cleanup(func() { kioskPaperSettle = old })

	pay := func(t *testing.T, policy string, noPaper bool) (*fakeReceiptPrinter, *http.ServeMux, string) {
		dp, mux := kioskGateSetup(t, "false")
		p, addr := startFakeReceiptPrinter(t)
		p.noPaper.Store(noPaper)
		for k, v := range map[string]string{keyPrinterMode: "network", keyPrinterAddress: addr, keyPrinterReceiptPolicy: policy} {
			if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), k, v); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(dp.AsyncWork.Wait)
		rec := kioskPost(mux, "/api/self-order/checkout", "method=card")
		if rec.Code != http.StatusOK {
			t.Fatalf("checkout: %d %s", rec.Code, rec.Body.String())
		}
		url := kioskTicketRe.FindString(rec.Body.String())
		if url == "" {
			t.Fatalf("confirmation offers no receipt: %s", rec.Body.String())
		}
		return p, mux, url
	}

	t.Run("button prints once", func(t *testing.T) {
		p, mux, url := pay(t, "ask", false)
		if rec := kioskGet(mux, url); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `hx-post="`+url+`"`) {
			t.Fatalf("no button: %d %s", rec.Code, rec.Body.String())
		}
		if rec := kioskPost(mux, url, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), enText(t, "selforder.receipt.take")) {
			t.Fatalf("print: %d %s", rec.Code, rec.Body.String())
		}
		if rec := kioskPost(mux, url, ""); rec.Code != http.StatusConflict {
			t.Fatalf("second copy: %d, want 409", rec.Code)
		}
		for i := 0; i < 100 && p.jobs.Load() == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if n := p.jobs.Load(); n != 1 {
			t.Fatalf("printed %d, want 1", n)
		}
	})
	t.Run("no paper is said before and after the tap", func(t *testing.T) {
		p, mux, url := pay(t, "ask", true)
		for name, rec := range map[string]string{"shown": kioskGet(mux, url).Body.String(), "tapped": kioskPost(mux, url, "").Body.String()} {
			if !strings.Contains(rec, enText(t, "selforder.receipt.no_paper")) {
				t.Errorf("%s: %s", name, rec)
			}
		}
		if p.jobs.Load() != 0 {
			t.Error("sent a receipt to a printer without paper")
		}
	})
	t.Run("always prints by itself", func(t *testing.T) {
		_, mux, url := pay(t, "always", false)
		body := kioskGet(mux, url).Body.String()
		if !strings.Contains(body, "receipt is printing") || strings.Contains(body, "hx-post") {
			t.Fatalf("want the printing note and no button: %s", body)
		}
	})
	t.Run("unknown ticket", func(t *testing.T) {
		_, mux, _ := pay(t, "ask", false)
		if rec := kioskPost(mux, "/api/self-order/receipt/1", ""); rec.Code != http.StatusConflict {
			t.Fatalf("%d, want 409", rec.Code)
		}
	})
}
