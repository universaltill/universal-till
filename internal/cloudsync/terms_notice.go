package cloudsync

// ADR-0289: the till's cloud half of the terms change notice. After a
// check-in that really reached the cloud, the till asks which new versions of
// the Merchant Terms or of the Data Processing Agreement its shop must be
// told about (once per start, then at most once in 24 hours) and sends the
// receipts a manager's showing or press left behind.
//
// Everything here runs on Start's goroutine, never on the sale path, and
// only after a contacted check-in: the till's existing contact rules
// (ADR-0148, ADR-0200) decide when the cloud is reached at all. The request
// carries the store id and the till's language, nothing else. The answer is
// re-validated (termsnotice.Clean). A cloud without the route, or with its
// switch off, answers 404 and the till then shows nothing from the cloud.
// Any other failure changes nothing and is tried again later.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

const (
	// termsNoticeEvery is the longest a running till goes without asking.
	termsNoticeEvery = 24 * time.Hour
	// termsNoticeRetry is how long a receipt the cloud refused waits.
	termsNoticeRetry = 24 * time.Hour
	termsNoticePath  = "/v1/stores/terms/notices"
)

// termsNoticeClock is this file's clock; tests pin it.
var termsNoticeClock = time.Now

// termsNoticeMem is per process: a restart asks again ("at the next start").
var termsNoticeMem struct {
	sync.Mutex
	fetchedAt time.Time
	refused   map[string]time.Time // notice id + level -> when the cloud refused it
}

// syncTermsNotices sends waiting receipts and, when due, pulls the notices.
// Best effort: it logs and never fails the check-in.
func syncTermsNotices(ctx context.Context, cfg *config.Config, settings *data.SettingsRepo, lang func() string) {
	if cfg == nil || settings == nil || cfg.Demo {
		return
	}
	m := enroll.Effective(cfg).Marketplace
	if m.EndpointURL == "" || m.StoreID == "" || m.MerchantToken == "" {
		return
	}
	base := strings.TrimRight(m.EndpointURL, "/") + termsNoticePath
	now := termsNoticeClock()
	sendTermsNoticeReceipts(ctx, settings, base, m.StoreID, m.MerchantToken, now)

	termsNoticeMem.Lock()
	due := termsNoticeMem.fetchedAt.IsZero() || now.Sub(termsNoticeMem.fetchedAt) >= termsNoticeEvery
	termsNoticeMem.Unlock()
	if !due {
		return
	}
	l := ""
	if lang != nil {
		l = lang()
	}
	q := url.Values{"store_id": {m.StoreID}, "lang": {l}}
	status, body, err := termsNoticeDo(ctx, http.MethodGet, base+"?"+q.Encode(), m.MerchantToken, nil)
	if err != nil {
		logging.L().Warnf("cloudsync: terms notices not read (will retry): %v", err)
		return
	}
	switch status {
	case http.StatusOK:
		var env struct {
			Data struct {
				Notices []json.RawMessage `json:"notices"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &env) != nil {
			logging.L().Warnf("cloudsync: ignoring a malformed terms notices answer")
			return
		}
		storeTermsNotices(ctx, settings, cleanTermsNotices(env.Data.Notices))
	case http.StatusNotFound:
		// An older cloud, or the switch is off: nothing from the cloud is
		// shown, also what was pulled before.
		storeTermsNotices(ctx, settings, nil)
	default:
		logging.L().Warnf("cloudsync: terms notices answered %d (will retry)", status)
		return
	}
	termsNoticeMem.Lock()
	termsNoticeMem.fetchedAt = now
	termsNoticeMem.Unlock()
}

// cleanTermsNotices decodes each item alone and re-validates it, so one bad
// item costs only itself. Logs carry ids, never text.
func cleanTermsNotices(raws []json.RawMessage) []termsnotice.Notice {
	var keep []termsnotice.Notice
	for _, raw := range raws {
		if len(keep) >= termsnotice.MaxItems {
			logging.L().Warnf("cloudsync: the cloud listed more than %d terms notices; the rest is dropped", termsnotice.MaxItems)
			break
		}
		var it termsnotice.Notice
		if err := json.Unmarshal(raw, &it); err != nil {
			logging.L().Warnf("cloudsync: dropped a malformed terms notice")
			continue
		}
		clean, err := termsnotice.Clean(it)
		if err != nil {
			logging.L().Warnf("cloudsync: dropped a terms notice: %v", err)
			continue
		}
		keep = append(keep, clean)
	}
	return keep
}

// storeTermsNotices saves the cleaned list and refreshes the status line.
func storeTermsNotices(ctx context.Context, settings *data.SettingsRepo, items []termsnotice.Notice) {
	if err := settings.SetMany(ctx, map[string]string{termsnotice.KeyPulled: termsnotice.EncodePulled(items)}); err != nil {
		logging.L().Warnf("cloudsync: terms notices not stored (will retry): %v", err)
		return
	}
	termsnotice.PublishFrom(func(key string) string {
		v, _, _ := settings.Get(ctx, key)
		return v
	})
}

// sendTermsNoticeReceipts posts what the cloud has not confirmed. A receipt
// the cloud refuses (a notice it does not know: one this build carries and
// the cloud does not) waits termsNoticeRetry, so a paid till's two-minute
// check-in does not repeat it.
func sendTermsNoticeReceipts(ctx context.Context, settings *data.SettingsRepo, base, storeID, token string, now time.Time) {
	raw, _, err := settings.Get(ctx, termsnotice.KeyState)
	if err != nil || raw == "" {
		return
	}
	st := termsnotice.ParseState(raw)
	var confirmed []termsnotice.Report
	for _, r := range termsnotice.PendingReports(st) {
		key := r.NoticeID + "|" + r.ReadAt + "|" + strconv.FormatBool(r.Stopped)
		termsNoticeMem.Lock()
		at, refused := termsNoticeMem.refused[key]
		termsNoticeMem.Unlock()
		if refused && now.Sub(at) < termsNoticeRetry {
			continue
		}
		// The role is "manager" or "owner": the page is closed to everyone
		// else, and a press approved with a manager PIN stores no role.
		role := r.Role
		if role != "owner" {
			role = "manager"
		}
		payload, _ := json.Marshal(map[string]any{
			"store_id": storeID, "notice_id": r.NoticeID, "shown_at": r.ShownAt, "read_at": r.ReadAt,
			"actor_role": role, "locale": r.Locale, "app_version": r.AppVersion,
			"text_sha256": r.TextSHA256, "from_build": r.FromBuild, "stopped": r.Stopped,
		})
		status, _, err := termsNoticeDo(ctx, http.MethodPost, base+"/receipt", token, payload)
		switch {
		case err != nil:
			logging.L().Warnf("cloudsync: terms notice receipt not sent (will retry): %v", err)
			return
		case status == http.StatusOK:
			confirmed = append(confirmed, r)
		default:
			logging.L().Warnf("cloudsync: terms notice receipt for %s answered %d (waits a day)", r.NoticeID, status)
			termsNoticeMem.Lock()
			if termsNoticeMem.refused == nil {
				termsNoticeMem.refused = map[string]time.Time{}
			}
			termsNoticeMem.refused[key] = now
			termsNoticeMem.Unlock()
		}
	}
	if len(confirmed) == 0 {
		return
	}
	// The marks go into the value as it is NOW: a press made while a POST was
	// in flight is newer than what was sent and must stay unreported.
	cur, _, _ := settings.Get(ctx, termsnotice.KeyState)
	latest := termsnotice.ParseState(cur)
	for _, r := range confirmed {
		latest = termsnotice.MarkReported(latest, r) // never moves a record back

	}
	if err := settings.SetMany(ctx, map[string]string{termsnotice.KeyState: latest.Encode()}); err != nil {
		logging.L().Warnf("cloudsync: terms notice receipt marks not stored: %v", err)
	}
}

// termsNoticeDo is one bounded request with the till's device credential.
func termsNoticeDo(ctx context.Context, method, target, token string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, termsnotice.MaxAnswerBytes))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, out, nil
}
