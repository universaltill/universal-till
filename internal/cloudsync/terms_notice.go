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
	// termsAskEvery is the same while the shop is asked to choose: an
	// acceptance given on my. or on another till must close the page soon.
	termsAskEvery = 10 * time.Minute
	// termsNoticeRetry is how long a receipt waits that did not get through
	// (no answer, 408, 429 or 5xx): the cloud may take it later.
	termsNoticeRetry = time.Hour
	// termsNoticeRefused is how long a receipt waits that the cloud refused
	// (any other answer): asking again soon would give the same answer. A
	// final refusal (termsNoticeFinal) is not sent again at all.
	termsNoticeRefused = 24 * time.Hour
	termsNoticePath    = "/v1/stores/terms/notices"
	termsAcceptPath    = "/v1/stores/terms"
)

// termsNoticeClock is this file's clock; tests pin it.
var termsNoticeClock = time.Now

// termsNoticeMem is per process: a restart asks again ("at the next start").
var termsNoticeMem struct {
	sync.Mutex
	fetchedAt time.Time
	fetchedBy string               // the shop it was asked for: another shop is asked at once
	waitUntil map[string]time.Time // shop, notice id and report -> when a failed receipt may be sent again
}

// termsAskWaits: the cloud asked this shop for its choice and nobody answered.
func termsAskWaits(ctx context.Context, settings *data.SettingsRepo, storeID string) bool {
	get := func(key string) string {
		v, _, _ := settings.Get(ctx, key)
		return v
	}
	for _, n := range termsnotice.Open(termsnotice.ParsePulled(get(termsnotice.KeyPulled), storeID), termsnotice.ParseState(get(termsnotice.KeyState), storeID)) {
		if n.AcceptRequired {
			return true
		}
	}
	return false
}

// syncTermsNotices sends waiting receipts and, when due, pulls the notices.
// Best effort: it logs and never fails the check-in. accepted: the cloud took
// an acceptance just now.
func syncTermsNotices(ctx context.Context, cfg *config.Config, settings *data.SettingsRepo, lang func() string) (accepted bool) {
	if cfg == nil || settings == nil || cfg.Demo {
		return accepted
	}
	m := enroll.Effective(cfg).Marketplace
	if m.EndpointURL == "" || m.StoreID == "" || m.MerchantToken == "" {
		return accepted
	}
	root := strings.TrimRight(m.EndpointURL, "/")
	base := root + termsNoticePath
	now := termsNoticeClock()
	accepted = sendTermsAcceptances(ctx, settings, root+termsAcceptPath, m.StoreID, m.MerchantToken, now)
	sendTermsNoticeReceipts(ctx, settings, base, m.StoreID, m.MerchantToken, now)

	termsNoticeMem.Lock()
	every := termsNoticeEvery
	if termsAskWaits(ctx, settings, m.StoreID) {
		every = termsAskEvery
	}
	due := termsNoticeMem.fetchedAt.IsZero() || termsNoticeMem.fetchedBy != m.StoreID || now.Sub(termsNoticeMem.fetchedAt) >= every
	termsNoticeMem.Unlock()
	if !due {
		return accepted
	}
	l := ""
	if lang != nil {
		l = lang()
	}
	q := url.Values{"store_id": {m.StoreID}, "lang": {l}}
	if !enroll.AutoRegistered(ctx, settings) {
		// The cloud cannot know it, and asks only a shop that uses the cloud
		// service to accept the terms (ADR-0289 decision 18).
		q.Set("registered_by", "person")
	}
	status, body, err := termsNoticeDo(ctx, http.MethodGet, base+"?"+q.Encode(), m.MerchantToken, nil)
	if err != nil {
		logging.L().Warnf("cloudsync: terms notices not read (will retry): %v", err)
		return accepted
	}
	// Any HTTP answer counts as asked: a cloud that says 401 or 500 says it
	// at every check-in, and a paid till checks in every two minutes.
	termsNoticeMem.Lock()
	termsNoticeMem.fetchedAt, termsNoticeMem.fetchedBy = now, m.StoreID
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
			return accepted
		}
		storeTermsNotices(ctx, settings, m.StoreID, cleanTermsNotices(env.Data.Notices))
	case http.StatusNotFound:
		// The switch is off: nothing from the cloud is shown, also what was
		// pulled before.
		storeTermsNotices(ctx, settings, m.StoreID, nil)
	default:
		logging.L().Warnf("cloudsync: terms notices answered %d (asks again in 24 hours)", status)
	}
	return accepted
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

// storeTermsNotices saves the cleaned list with the shop it is for, lets a
// receipt go out again that was refused before the cloud knew its notice, and
// refreshes the status line.
func storeTermsNotices(ctx context.Context, settings *data.SettingsRepo, storeID string, items []termsnotice.Notice) {
	before, _, _ := settings.Get(ctx, termsnotice.KeyPulled)
	if err := settings.SetMany(ctx, map[string]string{termsnotice.KeyPulled: termsnotice.EncodePulled(items, storeID)}); err != nil {
		logging.L().Warnf("cloudsync: terms notices not stored: %v", err)
		return
	}
	if err := changeTermsNoticeRecord(ctx, settings, storeID, func(st termsnotice.State) (termsnotice.State, bool) {
		st, served := termsnotice.ServedAgain(st, termsnotice.ParsePulled(before, storeID), items)
		st, asked := termsnotice.AskedAgain(st, items)
		return st, served || asked
	}); err != nil {
		logging.L().Warnf("cloudsync: terms notice record not changed: %v", err)
	}
	publishTermsNoticeFlag(ctx, settings, storeID)
}

// changeTermsNoticeRecord changes this till's record in one step. storeID is
// the shop the request was made for: when the till was paired with another
// shop meanwhile, the record is not this shop's any more and stays as it is.
func changeTermsNoticeRecord(ctx context.Context, settings *data.SettingsRepo, storeID string, change func(termsnotice.State) (termsnotice.State, bool)) error {
	_, err := termsnotice.Update(func(key string) (string, error) {
		v, _, err := settings.Get(ctx, key)
		return v, err
	}, func(raw string) error {
		return settings.SetMany(ctx, map[string]string{termsnotice.KeyState: raw})
	}, func() string { return storeID }, func(st termsnotice.State) (termsnotice.State, bool) {
		if len(st) == 0 {
			return st, false
		}
		return change(st)
	})
	return err
}

func publishTermsNoticeFlag(ctx context.Context, settings *data.SettingsRepo, storeID string) {
	termsnotice.PublishFrom(func(key string) string {
		v, _, _ := settings.Get(ctx, key)
		return v
	}, storeID)
}

// termsNoticeAnswer is what the cloud answers to a receipt: the shop's stored
// days (another till or my. may have been first).
type termsNoticeAnswer struct {
	NoticeID string `json:"notice_id"`
	ToldAt   string `json:"told_at"`
	ReadAt   string `json:"read_at"`
	// ChoiceDay: see termsnotice.Notice.
	ChoiceDay string `json:"choice_day"`
}

// termsNoticeWait is how long a receipt waits after this status (0 = no HTTP
// answer).
func termsNoticeWait(status int) time.Duration {
	if status == 0 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		return termsNoticeRetry
	}
	return termsNoticeRefused
}

// termsNoticeFinal: the cloud read the receipt and will never take it (it
// does not know the notice, or the showing was outside its live days). Not
// 401, 403 or 404: a new credential or the switch can change those.
func termsNoticeFinal(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusGone || status == http.StatusUnprocessableEntity
}

// sendTermsNoticeReceipts posts what the cloud has not confirmed. A receipt
// stays in the till's record until the cloud confirms it, so none is lost;
// after a failure it waits (termsNoticeWait), so a paid till's two-minute
// check-in does not repeat it. A final refusal is stored: that receipt is
// not sent again, also after a restart.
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
	var refused []termsnotice.Report
	for _, r := range termsnotice.PendingReports(termsnotice.ParseState(raw, storeID)) {
		key := storeID + "|" + r.NoticeID + "|" + r.Key()
		termsNoticeMem.Lock()
		waits := now.Before(termsNoticeMem.waitUntil[key])
		termsNoticeMem.Unlock()
		if waits {
			continue
		}
		// The page is open to holders of the settings grant only. The till's
		// roles have no owner, so what it can truly say is "manager".
		msg := map[string]any{
			"store_id": storeID, "notice_id": r.NoticeID, "shown_at": r.ShownAt, "read_at": r.ReadAt,
			"actor_role": "manager", "locale": r.Locale, "app_version": r.AppVersion,
			"text_sha256": r.TextSHA256, "from_build": r.FromBuild, "stopped": r.Stopped,
		}
		if r.Choice {
			msg["choice"], msg["choice_text_sha256"], msg["declined_at"] = true, r.ChoiceSHA256, r.DeclinedAt
			msg["undecided_at"] = r.UndecidedAt
		}
		payload, _ := json.Marshal(msg)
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
		if err == nil && termsNoticeFinal(status) {
			refused = append(refused, r)
			logging.L().Warnf("cloudsync: terms notice receipt for %s refused for good (%d); it is not sent again", r.NoticeID, status)
		} else if err != nil {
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
	if len(confirmed)+len(refused) == 0 {
		return
	}
	// The marks go into the value as it is NOW: a press made while a POST was
	// in flight is newer than what was sent and must stay unreported.
	if err := changeTermsNoticeRecord(ctx, settings, storeID, func(latest termsnotice.State) (termsnotice.State, bool) {
		for _, c := range confirmed {
			latest = termsnotice.MarkReported(latest, c.report) // never moves a record back
			latest = termsnotice.WithAnswer(latest, c.report.NoticeID, c.answer.ToldAt, c.answer.ReadAt)
			latest = termsnotice.WithChoiceDay(latest, c.report.NoticeID, c.answer.ChoiceDay)
		}
		for _, r := range refused {
			latest = termsnotice.MarkRefused(latest, r)
		}
		return latest, true
	}); err != nil {
		logging.L().Warnf("cloudsync: terms notice receipt marks not stored: %v", err)
		return
	}
	publishTermsNoticeFlag(ctx, settings, storeID) // the answer may say the shop read it elsewhere
}

// sendTermsAcceptances posts what a manager accepted on the till's accept page
// (ADR-0289 amendment 2026-12-31). It runs before the pull, so the pull no
// longer asks. Kept until the cloud confirms it. 409: the agreement has a
// newer version than the page showed, so the acceptance is dropped and the
// notices are pulled again at once: the shop is asked with the new version.
func sendTermsAcceptances(ctx context.Context, settings *data.SettingsRepo, target, storeID, token string, now time.Time) (accepted bool) {
	raw, _, err := settings.Get(ctx, termsnotice.KeyState)
	if err != nil || raw == "" {
		return accepted
	}
	for _, a := range termsnotice.PendingAcceptances(termsnotice.ParseState(raw, storeID)) {
		key := storeID + "|" + a.NoticeID + "|accept|" + a.DPAVersion
		termsNoticeMem.Lock()
		waits := now.Before(termsNoticeMem.waitUntil[key])
		termsNoticeMem.Unlock()
		if waits {
			continue
		}
		// The till's roles have no owner, so it can only say "manager".
		msg := map[string]string{
			"store_id": storeID, "terms_version": a.Version, "dpa_version": a.DPAVersion,
			"terms_locale": a.Locale, "actor_role": "manager", "app_version": a.AppVersion,
			"accepted_at": a.At,
		}
		if a.TextSHA256 != "" {
			msg["choice_text_sha256"] = a.TextSHA256
		}
		payload, _ := json.Marshal(msg)
		status, _, err := termsNoticeDo(ctx, http.MethodPost, target, token, payload)
		var change func(termsnotice.State) (termsnotice.State, bool)
		var mark func() error
		switch {
		case err == nil && status == http.StatusOK:
			accepted = true
			change = func(st termsnotice.State) (termsnotice.State, bool) { return termsnotice.MarkAccepted(st, a), true }
			mark = func() error { return enroll.MarkTermsSent(ctx, settings) }
		case err == nil && status == http.StatusConflict:
			change = func(st termsnotice.State) (termsnotice.State, bool) { return termsnotice.VoidAcceptance(st, a), true }
			mark = func() error { return enroll.ClearTermsAcceptance(ctx, settings) }
			termsNoticeMem.Lock()
			termsNoticeMem.fetchedAt = time.Time{}
			termsNoticeMem.Unlock()
			logging.L().Warnf("cloudsync: the acceptance of %s names an older agreement; the shop is asked again", a.Version)
		default:
			wait := termsNoticeWait(status)
			logging.L().Warnf("cloudsync: terms acceptance not taken (status %d, tries again in %v): %v", status, wait, err)
			termsNoticeMem.Lock()
			if termsNoticeMem.waitUntil == nil {
				termsNoticeMem.waitUntil = map[string]time.Time{}
			}
			termsNoticeMem.waitUntil[key] = now.Add(wait)
			termsNoticeMem.Unlock()
			continue
		}
		if err := changeTermsNoticeRecord(ctx, settings, storeID, change); err != nil {
			logging.L().Warnf("cloudsync: terms acceptance mark not stored: %v", err)
			continue
		}
		// What Settings shows is this till's, not the shop's: only while the till
		// is still in the shop that answered.
		if !enroll.InShop(ctx, settings, storeID) {
			return accepted
		}
		if err := mark(); err != nil {
			logging.L().Warnf("cloudsync: terms acceptance marker for Settings not stored: %v", err)
		}
		publishTermsNoticeFlag(ctx, settings, storeID)
	}
	return accepted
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
