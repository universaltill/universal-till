package cloudsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7738: pushSync keeps the cloud's answer to the shop_details block
// of this POST (200 and 402), leniently, and never fails the tick over it.

const answerStoredBlock = `{"held":"shared","shared_since":"2029-12-01T10:00:00Z","report":"stored","collecting":true}` // fixed-date:ok far future

// answerCloud replies with status and a body whose data carries shopDetails
// (raw JSON; "" omits the key) beside the entitlement and a directive list.
func answerCloud(t *testing.T, status int, shopDetails string, rawBody string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if rawBody != "" {
			_, _ = w.Write([]byte(rawBody))
			return
		}
		body := `{"data":{"directives":[]`
		if shopDetails != "" {
			body += `,"shop_details":` + shopDetails
		}
		body += `},"error":null}`
		if status == http.StatusPaymentRequired {
			body = `{"data":{"entitlement":` + planRequiredBlock
			if shopDetails != "" {
				body += `,"shop_details":` + shopDetails
			}
			body += `},"error":{"code":"plan_required","message":"x"}}`
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func answerKeys(t *testing.T, s *data.SettingsRepo) (state, at, report string) {
	t.Helper()
	ctx := context.Background()
	state, _, _ = s.Get(ctx, shopdetails.KeyCloudState)
	at, _, _ = s.Get(ctx, shopdetails.KeyCloudAt)
	report, _, _ = s.Get(ctx, shopdetails.KeyCloudReport)
	return
}

// postWith builds the request, puts block on it as the shop_details of the
// first device (nil: none) and pushes it.
func postWith(t *testing.T, srvURL string, block map[string]any, pre map[string]string) (*data.SettingsRepo, []directive, error) {
	t.Helper()
	cfg, d := bootEnrolledTill(t, srvURL)
	settings := data.NewSettingsRepo(d.DB)
	ctx := context.Background()
	if pre != nil {
		if err := settings.SetMany(ctx, pre); err != nil {
			t.Fatal(err)
		}
	}
	req := buildSyncRequest(ctx, cfg, settings, Hooks{})
	if len(req.devices) == 0 {
		t.Fatal("no device in request")
	}
	delete(req.devices[0], shopDetailsField)
	if block != nil {
		req.devices[0][shopDetailsField] = block
	}
	dirs, err := pushSync(ctx, cfg, settings, req)
	return settings, dirs, err
}

func TestPushSyncRecordsShopDetailsAnswer(t *testing.T) {
	srv := answerCloud(t, http.StatusOK, answerStoredBlock, "")
	s, _, err := postWith(t, srv.URL, sharedBlock, nil)
	if err != nil {
		t.Fatal(err)
	}
	state, at, report := answerKeys(t, s)
	if state != shopdetails.CloudStored || at != "2029-12-01T10:00:00Z" { // fixed-date:ok far future
		t.Fatalf("state=%q at=%q", state, at)
	}
	if report != shopdetails.Digest(sharedBlock) {
		t.Fatalf("report digest %q != digest of the sent block", report)
	}
}

func TestPushSync402RecordsShopDetailsAnswer(t *testing.T) {
	srv := answerCloud(t, http.StatusPaymentRequired, `{"held":"none","report":"not_stored","collecting":false}`, "")
	s, _, err := postWith(t, srv.URL, sharedBlock, nil)
	if _, ok := planRequired(err); !ok {
		t.Fatalf("want plan_required, got %v", err)
	}
	if state, at, _ := answerKeys(t, s); state != shopdetails.CloudNotCollected || at != "" {
		t.Fatalf("state=%q at=%q", state, at)
	}
}

func TestPushSync402WithoutBlockRecordsUnconfirmed(t *testing.T) {
	srv := answerCloud(t, http.StatusPaymentRequired, "", "")
	s, _, _ := postWith(t, srv.URL, sharedBlock, nil)
	if state, at, _ := answerKeys(t, s); state != shopdetails.CloudUnconfirmed || at == "" {
		t.Fatalf("state=%q at=%q", state, at)
	}
}

func TestPushSyncAnswerWithoutBlockRecordsUnconfirmed(t *testing.T) {
	srv := answerCloud(t, http.StatusOK, "", "")
	s, _, err := postWith(t, srv.URL, sharedBlock, nil)
	if err != nil {
		t.Fatal(err)
	}
	state, at, report := answerKeys(t, s)
	if state != shopdetails.CloudUnconfirmed || at == "" || report != shopdetails.Digest(sharedBlock) {
		t.Fatalf("state=%q at=%q report=%q", state, at, report)
	}
}

func TestPushSyncMalformedShopDetailsAnswerNeverFailsTick(t *testing.T) {
	for _, bad := range []string{`"x"`, `{"held":`, `[1]`, `{"held":"maybe"}`, `7`} {
		srv := answerCloud(t, http.StatusOK, "", `{"data":{"directives":[{"id":"d1","kind":"noop"}],"entitlement":`+planRequiredBlock+`,"shop_details":`+bad+`},"error":null}`)
		s, dirs, err := postWith(t, srv.URL, sharedBlock, nil)
		if bad == `{"held":` {
			// the whole body is undecodable: a tick error, nothing recorded
			if err == nil {
				t.Fatalf("%s: want decode error", bad)
			}
			if state, _, _ := answerKeys(t, s); state != "" {
				t.Fatalf("%s: recorded %q on a failed decode", bad, state)
			}
			continue
		}
		if err != nil || len(dirs) != 1 {
			t.Fatalf("%s: err=%v dirs=%d", bad, err, len(dirs))
		}
		if state, _, _ := answerKeys(t, s); state != shopdetails.CloudUnconfirmed {
			t.Fatalf("%s: state=%q", bad, state)
		}
	}
}

func TestPushSyncRecordsWithdrawn(t *testing.T) {
	srv := answerCloud(t, http.StatusOK, `{"held":"withdrawn","report":"stored","collecting":false}`, "")
	s, _, err := postWith(t, srv.URL, withdrawBlock, nil)
	if err != nil {
		t.Fatal(err)
	}
	if state, at, _ := answerKeys(t, s); state != shopdetails.CloudWithdrawn || at != "" {
		t.Fatalf("state=%q at=%q", state, at)
	}
}

func TestPushSyncWithoutSentShopDetailsRecordsNothing(t *testing.T) {
	srv := answerCloud(t, http.StatusOK, answerStoredBlock, "")
	pre := map[string]string{shopdetails.KeyCloudState: shopdetails.CloudWaiting, shopdetails.KeyCloudAt: "", shopdetails.KeyCloudReport: "keep"}
	s, _, err := postWith(t, srv.URL, nil, pre)
	if err != nil {
		t.Fatal(err)
	}
	if state, _, report := answerKeys(t, s); state != shopdetails.CloudWaiting || report != "keep" {
		t.Fatalf("pre-seeded keys changed: %q %q", state, report)
	}
}

func TestPushSyncServerErrorRecordsNothing(t *testing.T) {
	srv := answerCloud(t, http.StatusInternalServerError, answerStoredBlock, `{"data":{"shop_details":`+answerStoredBlock+`},"error":{"code":"boom"}}`)
	s, _, err := postWith(t, srv.URL, sharedBlock, nil)
	if err == nil {
		t.Fatal("want error")
	}
	if state, _, _ := answerKeys(t, s); state != "" {
		t.Fatalf("recorded %q on a 500", state)
	}
}
