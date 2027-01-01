package cloudsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// ADR-0289, second review: the terms travel on a refused check-in too.
// A cloud that refuses the sync (local plan, lapsed, or stopped by ADR-0289) but serves the terms routes.
func refusedRound(t *testing.T, syncStatus int, st string) (paths []string) {
	t.Helper()
	useRealSyncGate(t)
	resetTillAuth(t)
	pinOperatorNow(t, startupDay)
	resetTermsNoticeSync()
	t.Cleanup(func() { resetTermsNoticeSync(); termsnotice.Publish(nil, nil) })
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/stores/sync", "/v1/stores/checkin":
			if syncStatus == http.StatusPaymentRequired {
				writePlanRequired(w)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"directives": nil}})
		case "/v1/stores/terms/notices":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"notices": []any{}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	t.Cleanup(srv.Close)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	ctx := context.Background()
	_ = s.Set(ctx, entitlement.KeySubscriptionStatus, "lapsed")
	if st != "" {
		_ = s.Set(ctx, termsnotice.KeyState, st)
	}
	OpenOperatorWindow(2 * time.Minute) // what the opening page's "Accept" does
	err := syncRound(ctx, testCfg(srv.URL), db, Hooks{})
	t.Logf("sync=%d err=%v calls=%v", syncStatus, err, paths)
	return paths
}

func hasCall(p []string, want string) bool {
	for _, x := range p {
		if x == want {
			return true
		}
	}
	return false
}

func acceptedState() string {
	n := termsnotice.Notice{ID: termsnotice.AcceptVersion, Document: termsnotice.DocMerchantTerms, Version: termsnotice.AcceptVersion,
		Kind: termsnotice.KindAcceptance, AcceptRequired: true, DPAVersion: "dpa-v1.2"}
	now := time.Now()
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: now, By: "m1"})
	st, _ = termsnotice.ChoiceShown(st, n, now, "x")
	st, _ = termsnotice.Accept(st, n, termsnotice.AcceptInput{Now: now, By: "m1", Role: "manager", Locale: "en"})
	return st.Encode("store-1")
}

func TestTermsChoice_AcceptanceOfAPayingShopIsSent(t *testing.T) {
	if !hasCall(refusedRound(t, 200, acceptedState()), "POST /v1/stores/terms") {
		t.Error("control: not sent")
	}
}
func TestTermsChoice_AcceptanceOfAStoppedShopIsSent(t *testing.T) {
	if !hasCall(refusedRound(t, 402, acceptedState()), "POST /v1/stores/terms") {
		t.Error("the acceptance never leaves the till while the cloud answers 402, so it cannot bring the service back")
	}
}
func TestTermsChoice_AShopWithoutAPlanIsAsked(t *testing.T) {
	if !hasCall(refusedRound(t, 402, ""), "GET /v1/stores/terms/notices") {
		t.Error("a shop without a paid plan never reads the notices")
	}
}

// Stopped for want of an acceptance: once the cloud has it, the same round
// checks in again and the plan is back, with nobody pressing anything.
func TestTermsChoice_AnAcceptanceBringsTheServiceBackByItself(t *testing.T) {
	useRealSyncGate(t)
	resetTillAuth(t)
	pinOperatorNow(t, startupDay)
	resetTermsNoticeSync()
	t.Cleanup(func() { resetTermsNoticeSync(); termsnotice.Publish(nil, nil) })
	accepted, posts := false, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/stores/terms":
			accepted = true
		case r.URL.Path == "/v1/stores/sync":
			posts++
			if !accepted {
				writePlanRequired(w)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"directives": nil, "entitlement": map[string]any{
				"plan": "shop", "subscription_status": "active", "expires_at": nil, "refreshed_at": time.Now().UTC().Format(time.RFC3339)}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	}))
	t.Cleanup(srv.Close)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	ctx := context.Background()
	if err := s.SetMany(ctx, map[string]string{entitlement.KeySubscriptionStatus: "lapsed", termsnotice.KeyState: acceptedState()}); err != nil {
		t.Fatal(err)
	}
	OpenOperatorWindow(2 * time.Minute)
	if err := syncRound(ctx, testCfg(srv.URL), db, Hooks{}); err != nil {
		t.Errorf("the round ends refused: %v", err)
	}
	if v, _, _ := s.Get(ctx, entitlement.KeySubscriptionStatus); v != "active" || posts != 2 {
		t.Errorf("status %q after %d check-ins; want active after 2", v, posts)
	}
}
