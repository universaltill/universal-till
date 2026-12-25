package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8587, the proven case on the real host: a compiled card plugin runs in
// the WASM runtime and talks HTTP to a fake provider that pays the refund out
// and then hangs up.

type httpLedger struct {
	mu   sync.Mutex
	made []map[string]any
	lose bool
}

func (l *httpLedger) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.Method == http.MethodPost {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		l.made = append(l.made, m)
		if l.lose {
			l.lose = false
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
			return
		}
		_, _ = w.Write([]byte(`{}`))
		return
	}
	_ = json.NewEncoder(w).Encode(append([]map[string]any{}, l.made...))
}

func (l *httpLedger) paid() (sum int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.made {
		sum += int64(m["amount"].(float64))
	}
	return sum
}

func TestRefundRealHost_LostAnswerIsNeverPaidTwice(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	ledger := &httpLedger{}
	srv := httptest.NewServer(ledger)
	defer srv.Close()
	rig := newRefCardRig(t, func(int) string { return `"unused"` }, "")
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)

	// The compiled guest takes the place of the rig's in-process plugin.
	const id = "com.universaltill.payment-demo"
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Join(paths.Plugins(), id, "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.providerURL="+srv.URL, "-o", filepath.Join(dir, "plugin.wasm"), "./testdata/refund_ledger_guest")
	build.Dir = filepath.Join(filepath.Dir(file), "..", "plugins")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	rig.exec(t, `UPDATE plugins SET entrypoint = './plugin.wasm', install_state = 'installed', trust_level = 'trusted'`)
	rig.exec(t, `INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('p-net', '`+id+`', 'net:127.0.0.1', 1)`)
	bus := plugins.SharedBus(rig.dp.Db)
	bus.ResetSubscribers()
	t.Cleanup(bus.ResetSubscribers)
	rig.dp.Pm.Wasm.Sync(t.Context(), rig.dp.Db)
	if !bus.HasSubscribers("payment.demopay.refund") {
		t.Fatal("the plugin did not load")
	}

	m := &moneyRig{refCardRig: rig, t: t, prov: &ledgerProvider{paid: map[string]int64{}}}
	rig.sell(t, `[{"method":"demopay","amount":480}]`)
	m.receipt = rig.receiptNo(t, 1)
	check := func(when string, paid, booked int64) {
		t.Helper()
		if p, b := ledger.paid(), m.booked("demopay"); p != paid || b != booked {
			t.Fatalf("%s: paid out %d, booked %d, want %d and %d", when, p, b, paid, booked)
		}
	}
	ledger.lose = true
	if code, body := m.refundBy("demopay", 1); code != http.StatusPaymentRequired || !strings.Contains(body, enText(t, "refund.error.outcome_unknown")) {
		t.Fatalf("lost answer = %d %s", code, body)
	}
	m.restart()
	leg := rig.refundLegs(t, data.LegWarned)[0]
	check("lost", 120, 0)

	m.oldButton(leg) // till v0.45.1
	for _, qty := range []int{1, 2} {
		if code, _ := m.refundBy("demopay", qty); code != http.StatusConflict {
			t.Errorf("undecided, %d pieces = %d, want 409", qty, code)
		}
	}
	m.say(leg, "not_refunded", 200) // wrong
	for _, qty := range []int{1, 2} {
		if code, body := m.refundBy("demopay", qty); code != http.StatusPaymentRequired || !strings.Contains(body, enText(t, "refund.error.declined_earlier_unconfirmed")) {
			t.Errorf("wrong answer, %d pieces = %d %s", qty, code, body)
		}
	}
	check("nothing sent", 120, 0)
	m.say(leg, "refunded", 200)
	check("corrected", 120, 120)
	for i, qty := range []int{1, 2} { // real further refunds: same amount, other amount
		if code, body := m.refundBy("demopay", qty); code != 200 {
			t.Fatalf("further refund = %d %s", code, body)
		}
		check(fmt.Sprintf("further refund %d", i+1), int64(240+240*i), int64(240+240*i))
	}
}
