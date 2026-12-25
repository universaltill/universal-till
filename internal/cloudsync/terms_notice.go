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
// re-validated (termsnotice.Clean). A cloud with the switch off answers 404
// and the till then shows nothing from the cloud. A cloud from before the
// route answers 401. That and any other failure change nothing. Whatever the
// cloud answers, the till asks again only after 24 hours.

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
	// termsNoticeRetry is how long a receipt waits that did not get through
	// (no answer, 408, 429 or 5xx): the cloud may take it later.
	termsNoticeRetry = time.Hour
	// termsNoticeRefused is how long a receipt waits that the cloud refused
	// (any other answer): asking again soon would give the same answer.
	termsNoticeRefused = 24 * time.Hour
	termsNoticePath    = "/v1/stores/terms/notices"
)

// termsNoticeClock is this file's clock; tests pin it.
var termsNoticeClock = time.Now

// termsNoticeMem is per process: a restart asks again ("at the next start").
var termsNoticeMem struct {
	sync.Mutex
	fetchedAt time.Time
	waitUntil map[string]time.Time // notice id + level -> when a failed receipt may be sent again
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
	// Any HTTP answer counts as asked: a cloud that says 401 or 500 says it
	// at every check-in, and a paid till checks in every two minutes.
	termsNoticeMem.Lock()
	termsNoticeMem.fetchedAt = now
	termsNoticeMem.Unlock()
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
		// The switch is off: nothing from the cloud is shown, also what was
		// pulled before.
		storeTermsNotices(ctx, settings, nil)
	default:
		logging.L().Warnf("cloudsync: terms notices answered %d (asks again in 24 hours)", status)
	}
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
		logging.L().Warnf("cloudsync: terms notices not stored: %v", err)
		return
	}
	publishTermsNoticeFlag(ctx, settings)
}

func publishTermsNoticeFlag(ctx context.Context, settings *data.SettingsRepo) {
	termsnotice.PublishFrom(func(key string) string {
		v, _, _ := settings.Get(ctx, key)
		return v
	})
}

// termsNoticeAnswer is what the cloud answers to a receipt: the shop's stored
// days (another till or my. may have been first).
type termsNoticeAnswer struct {
	NoticeID string `json:"notice_id"`
	ToldAt   string `json:"told_at"`
	ReadAt   string `json:"read_at"`
}

// termsNoticeWait is how long a receipt waits after this status (0 = no HTTP
// answer).
func termsNoticeWait(status int) time.Duration {
	if status == 0 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		return termsNoticeRetry
	}
	return termsNoticeRefused
}

// sendTermsNoticeReceipts posts what the cloud has not confirmed. A receipt
// stays in the till's record until the cloud confirms it, so none is lost;
// after a failure it waits (termsNoticeWait), so a paid till's two-minute
// check-in does not repeat it.
func sendTermsNoticeReceipts(ctx context.Context, settings *data.SettingsRepo, base, storeID, token string, now time.Time) {
	raw, _, err := settings.Get(ctx, termsnotice.KeyState)
	if err != nil || raw == "" {
		return
	}
	type confirmation struct {
		report termsnotice.Report
		answer termsNoticeAnswer
	}
	var confirmed []confirmation
	for _, r := range termsnotice.PendingReports(termsnotice.ParseState(raw)) {
		key := r.NoticeID + "|" + r.ReadAt + "|" + strconv.FormatBool(r.Stopped)
		termsNoticeMem.Lock()
		waits := now.Before(termsNoticeMem.waitUntil[key])
		termsNoticeMem.Unlock()
		if waits {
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
		status, body, err := termsNoticeDo(ctx, http.MethodPost, base+"/receipt", token, payload)
		if err == nil && status == http.StatusOK {
			var env struct {
				Data struct {
					Receipt termsNoticeAnswer `json:"receipt"`
				} `json:"data"`
			}
			// An unreadable answer is still a 200: the receipt is stored and
			// the days come with the next pull.
			if json.Unmarshal(body, &env) != nil || env.Data.Receipt.NoticeID != r.NoticeID {
				env.Data.Receipt = termsNoticeAnswer{}
			}
			confirmed = append(confirmed, confirmation{r, env.Data.Receipt})
			continue
		}
		wait := termsNoticeWait(status)
		if err != nil {
			logging.L().Warnf("cloudsync: terms notice receipt not sent (tries again in %v): %v", wait, err)
		} else {
			logging.L().Warnf("cloudsync: terms notice receipt for %s answered %d (tries again in %v)", r.NoticeID, status, wait)
		}
		termsNoticeMem.Lock()
		if termsNoticeMem.waitUntil == nil {
			termsNoticeMem.waitUntil = map[string]time.Time{}
		}
		termsNoticeMem.waitUntil[key] = now.Add(wait)
		termsNoticeMem.Unlock()
		if err != nil {
			break // no connection: do not wait for one timeout per receipt
		}
	}
	if len(confirmed) == 0 {
		return
	}
	// The marks go into the value as it is NOW: a press made while a POST was
	// in flight is newer than what was sent and must stay unreported.
	cur, _, _ := settings.Get(ctx, termsnotice.KeyState)
	latest := termsnotice.ParseState(cur)
	for _, c := range confirmed {
		latest = termsnotice.MarkReported(latest, c.report) // never moves a record back
		latest = termsnotice.WithAnswer(latest, c.report.NoticeID, c.answer.ToldAt, c.answer.ReadAt)
	}
	if err := settings.SetMany(ctx, map[string]string{termsnotice.KeyState: latest.Encode()}); err != nil {
		logging.L().Warnf("cloudsync: terms notice receipt marks not stored: %v", err)
		return
	}
	publishTermsNoticeFlag(ctx, settings) // the answer may say the shop read it elsewhere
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
