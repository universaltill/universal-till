package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
)

// Onboarding cloud tile (owner 2026-12-07): ClaimEmail asks the cloud to mail
// a one-time link. The cloud endpoint may not exist yet (404).

func claimEmailCfg(url string) *config.Config {
	return &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: url + "/api", StoreID: "store-1", MerchantToken: "tok-1"}}
}

func TestClaimEmail_PostsStoreEmailLocaleWithBearer(t *testing.T) {
	resetState()
	var got map[string]string
	var auth string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/stores/claim-email", func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := ClaimEmail(context.Background(), claimEmailCfg(srv.URL), "owner@example.com", "de"); err != nil {
		t.Fatalf("ClaimEmail: %v", err)
	}
	if auth != "Bearer tok-1" || got["store_id"] != "store-1" || got["email"] != "owner@example.com" || got["locale"] != "de" {
		t.Fatalf("cloud got auth=%q body=%v", auth, got)
	}
}

func TestClaimEmail_UnregisteredTill(t *testing.T) {
	resetState()
	err := ClaimEmail(context.Background(), &config.Config{}, "owner@example.com", "en")
	if !errors.Is(err, ErrTillNotRegistered) {
		t.Fatalf("err = %v, want ErrTillNotRegistered", err)
	}
}

func TestClaimEmail_404IsAStatusError(t *testing.T) {
	resetState()
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	err := ClaimEmail(context.Background(), claimEmailCfg(srv.URL), "owner@example.com", "en")
	var he *RegisterHTTPError
	if !errors.As(err, &he) || he.Status != http.StatusNotFound {
		t.Fatalf("err = %v, want a 404 RegisterHTTPError", err)
	}
}

// ADR-0253: the cloud answers 429 with Retry-After; the till keeps it for the page.
func TestClaimEmail_429KeepsRetryAfterAndStatusErrorsKeepTheirStatus(t *testing.T) {
	for _, status := range []int{400, 409, 429, 503} {
		resetState()
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/v1/stores/claim-email", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "1800")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"x"}`))
		})
		srv := httptest.NewServer(mux)
		err := ClaimEmail(context.Background(), claimEmailCfg(srv.URL), "owner@example.com", "en")
		srv.Close()
		var he *RegisterHTTPError
		if !errors.As(err, &he) || he.Status != status || he.RetryAfter != "1800" {
			t.Fatalf("status %d: err = %v (RetryAfter %q), want a status error carrying Retry-After 1800", status, err, func() string {
				if he != nil {
					return he.RetryAfter
				}
				return ""
			}())
		}
	}
}

func TestClaimEmail_202WithEmptyObjectIsSuccess(t *testing.T) {
	resetState()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/stores/claim-email", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := ClaimEmail(context.Background(), claimEmailCfg(srv.URL), "owner@example.com", "en"); err != nil {
		t.Fatalf("ClaimEmail 202 {}: %v", err)
	}
}
