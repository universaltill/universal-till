package pages

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/lantls"
)

// ut-docs#7345 (ADR-0228 S-1): an active relay between a joining till and the
// main till tries to make both screens show the same code. Real joiner handler
// -> relay (its own TLS certificate) -> real main till mux.

type relayMode int

const (
	relayLegacy relayMode = iota // strips the commitment: both sides legacy, relay grinds its own commitment
	relayOrderA                  // asks the main till first, forwards its nonce, then reveals its own
	relayOrderB                  // answers the joiner first, learns the joiner's nonce, then grinds
)

const relayGrind = 1 << 20

type relayAttacker struct {
	t         *testing.T
	mode      relayMode
	mainTLS   string // https base of the real main till
	tillID    string
	mainPin   string
	relayPin  string
	pc        *lantls.PinnedClient
	cJ        string
	cNonce    string
	nmFake    string
	nr        map[string]string // main request id -> relay nonce (order A)
	attempts  int
	hammerMax int
}

func (rl *relayAttacker) post(path string, body any) (int, []byte) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, rl.mainTLS+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, _, err := rl.pc.Exchange(req)
	if err != nil {
		rl.t.Fatalf("relay -> main: %v", err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// toMain sends one pair request of the relay's own; id "" when refused.
func (rl *relayAttacker) toMain(commitment, nonceCommit string) (id, mainNonce string) {
	body := map[string]string{"device_name": "Relay Till", "commitment": commitment}
	if nonceCommit != "" {
		body["nonce_commitment"] = nonceCommit
	}
	st, out := rl.post("/api/sync/pair-request", body)
	if st != http.StatusOK {
		return "", ""
	}
	var a struct {
		Data struct {
			ID        string `json:"id"`
			MainNonce string `json:"main_nonce"`
		} `json:"data"`
	}
	_ = json.Unmarshal(out, &a)
	rl.attempts++
	return a.Data.ID, a.Data.MainNonce
}

func (rl *relayAttacker) reveal(id, nonce string) {
	rl.post("/api/sync/pair-requests/"+id+"/reveal", map[string]string{"nonce": nonce})
}

// hammer: as many fresh requests of its own as the main till takes.
func (rl *relayAttacker) hammer() {
	for i := 0; i < rl.hammerMax; i++ {
		nr := newPairNonce()
		id, _ := rl.toMain(commitOf(newPairNonce()), nonceCommitment(nr))
		if id == "" {
			return
		}
		rl.reveal(id, nr)
	}
}

func (rl *relayAttacker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/sync/pair-request":
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		rl.cJ, rl.cNonce = in["commitment"], in["nonce_commitment"]
		ans := map[string]any{"pending_link": false}
		switch rl.mode {
		case relayLegacy:
			codeJ := derivedVerificationCode(rl.cJ, rl.tillID, rl.relayPin)
			cR := ""
			for i := 0; i < 1<<26; i++ { // until found: ~1e6 expected
				c := commitOf(fmt.Sprintf("g%d", i))
				if derivedVerificationCode(c, rl.tillID, rl.mainPin) == codeJ {
					cR = c
					break
				}
			}
			ans["id"], _ = rl.toMain(cR, "")
		case relayOrderA:
			nr := newPairNonce()
			id, nm := rl.toMain(commitOf(newPairNonce()), nonceCommitment(nr))
			rl.nr = map[string]string{id: nr}
			ans["id"], ans["main_nonce"] = id, nm
		case relayOrderB:
			rl.nmFake = newPairNonce()
			ans["id"], ans["main_nonce"] = "relay-"+newPairNonce()[:16], rl.nmFake
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": ans, "error": nil})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reveal"):
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch rl.mode {
		case relayOrderA:
			for id, nr := range rl.nr {
				rl.reveal(id, nr)
			}
		case relayOrderB:
			// Everything the joiner screen shows is known now. Grind the free
			// choices (commitment, nonce) against the main till's code, guessing
			// the one value it has not sent yet.
			codeJ := derivedVerificationCodeV2(rl.cJ, rl.tillID, rl.relayPin, in["nonce"], rl.nmFake)
			guess := strings.Repeat("0", 64)
			best := "g0"
			for i := 0; i < relayGrind; i++ {
				s := fmt.Sprintf("g%d", i)
				sum := sha256.Sum256([]byte("nr" + s))
				if derivedVerificationCodeV2(commitOf(s), rl.tillID, rl.mainPin, hex.EncodeToString(sum[:]), guess) == codeJ {
					best = s
					break
				}
			}
			sum := sha256.Sum256([]byte("nr" + best))
			nr := hex.EncodeToString(sum[:])
			if id, _ := rl.toMain(commitOf(best), nonceCommitment(nr)); id != "" {
				rl.reveal(id, nr)
			}
		}
		rl.hammer()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"status":"revealed"},"error":null}`))
	default:
		http.NotFound(w, r)
	}
}

var screenCode = regexp.MustCompile(`class="pairing-code"[^>]*>\s*(\d{6})\s*<`)

// runRelay returns whether any request on the main till shows the code the
// joining till's screen shows, and how many requests the relay got through.
func runRelay(t *testing.T, mode relayMode) (matched bool, attempts int, screen string) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	pmux, base, cert, tillID, _, _ := tlsPairingPrimary(t)
	tlsBase, _ := lantls.HTTPSBase(base)
	rl := &relayAttacker{t: t, mode: mode, mainTLS: tlsBase, tillID: tillID, mainPin: cert.Pin(),
		pc: lantls.NewPinnedClient(10*time.Second, ""), hammerMax: 30}
	relayBase, relayCert := serveTLSTill(t, rl)
	rl.relayPin = relayCert.Pin()

	rec := postPairStart(t, joinerMux(t), relayBase, tillID, "Bar Till")
	screen = rec.Body.String()
	m := screenCode.FindStringSubmatch(screen)
	if m == nil {
		t.Fatalf("joiner shows no code: %s", screen)
	}
	for _, c := range managerCodes(t, pmux) {
		if c.Code == m[1] {
			matched = true
		}
	}
	return matched, rl.attempts, screen
}

func TestPairingCode_RelayCannotMatch(t *testing.T) {
	if testing.Short() {
		t.Skip("grinds hashes")
	}
	// The harness can win against the original code: both sides legacy.
	if matched, _, screen := runRelay(t, relayLegacy); !matched {
		t.Fatalf("harness sanity: a relay must match the legacy code; screen %s", screen)
	} else if !strings.Contains(screen, "pairing-legacy-method") {
		t.Fatalf("a stripped request must show the legacy label: %s", screen)
	}
	// Commit-then-reveal: no match in 8 runs, both orders (chance 1e-6 per try).
	tries := 0
	for i := 0; i < 8; i++ {
		mode := relayOrderA
		if i%2 == 1 {
			mode = relayOrderB
		}
		matched, attempts, screen := runRelay(t, mode)
		tries += attempts
		if matched {
			t.Fatalf("run %d (mode %d): a relay matched the commit-then-reveal code", i, mode)
		}
		if strings.Contains(screen, "pairing-legacy-method") {
			t.Fatalf("run %d: v2 flow labelled legacy", i)
		}
	}
	if tries < 8 {
		t.Fatalf("the relay barely tried (%d requests through): the test proves nothing", tries)
	}
}

// stripProxy is a relay that only removes one field: the joiner's
// nonce_commitment on the way in, or the main till's main_nonce on the way
// back. It passes everything else through.
type stripProxy struct {
	t        *testing.T
	mainTLS  string
	pc       *lantls.PinnedClient
	stripReq bool
	stripAns bool
}

func (sp *stripProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if sp.stripReq && r.URL.Path == "/api/sync/pair-request" {
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		delete(in, "nonce_commitment")
		body, _ = json.Marshal(in)
	}
	req, _ := http.NewRequest(r.Method, sp.mainTLS+r.URL.Path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, _, err := sp.pc.Exchange(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if sp.stripAns && r.URL.Path == "/api/sync/pair-request" {
		var a map[string]any
		if json.Unmarshal(out, &a) == nil {
			if d, ok := a["data"].(map[string]any); ok {
				delete(d, "main_nonce")
			}
			out, _ = json.Marshal(a)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
}

func TestPairing_StrippingRelay_Labelled(t *testing.T) {
	for _, tc := range []struct {
		name          string
		req, ans      bool
		wantMainState string
	}{
		{"strip nonce_commitment", true, false, "legacy"},
		{"strip main_nonce", false, true, "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			pmux, base, _, tillID, _, _ := tlsPairingPrimary(t)
			tlsBase, _ := lantls.HTTPSBase(base)
			sp := &stripProxy{t: t, mainTLS: tlsBase, pc: lantls.NewPinnedClient(10*time.Second, ""), stripReq: tc.req, stripAns: tc.ans}
			relayBase, _ := serveTLSTill(t, sp)
			rec := postPairStart(t, joinerMux(t), relayBase, tillID, "Bar Till")
			if !strings.Contains(rec.Body.String(), "pairing-legacy-method") {
				t.Fatalf("the joiner's screen is not labelled: %s", rec.Body.String())
			}
			st := listState(t, pmux)
			if len(st) != 1 || st[0].State != tc.wantMainState {
				t.Fatalf("main till row %+v, want %s", st, tc.wantMainState)
			}
			if tc.wantMainState == "waiting" && st[0].Code != "" {
				t.Fatal("a waiting row shows a code")
			}
		})
	}
}
