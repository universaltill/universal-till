package cloudsync

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/catalogpull"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
)

// catalogAuthWarned is set once a 401/403 from the catalogue feed has been
// logged at Warn; reset once the feed accepts the credential again.
var catalogAuthWarned atomic.Bool

// catalogReportWarned is set once a failed apply-failures report has been
// logged at Warn; reset once a report is accepted.
var catalogReportWarned atomic.Bool

// catalogReportRejectedWarned is set once a 400 from the apply-failures
// report has been logged at Warn; reset once a report is accepted.
var catalogReportRejectedWarned atomic.Bool

// pullCloudCatalog runs the catalogue sync of a main till (ADR-0162; ut-docs
// #4463/#4464/#7443) and reports whether the catalogue changed. What it does
// depends on the cached entitlement mode (C) and the mode this till last
// finished a step for (S, catalogpull.ModeSeen):
//
//	C=cloud                     upload the outbox, pull the feed (S=adopting
//	                            first finishes the adoption whose complete
//	                            answer was lost)
//	C=adopting                  the adoption upload (ADR-0162 §6), started
//	                            first when S is not adopting
//	C=till, S=cloud             the handover: a last pull, then master again
//	C=till, S=adopting          the adoption never completed: the handover's
//	                            final pull until the feed answers 409, then
//	                            the outbox is dropped (A8)
//	C=till, S=till              nothing: two settings reads, no request
//
// The caller has already checked this is the main till and that this tick's
// check-in POST reached the cloud. Errors are logged, never returned: the
// state stays and the next trigger retries, so a catalogue failure can never
// turn a successful check-in into a failed one. Nothing here is on the sale
// path.
func pullCloudCatalog(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks) bool {
	sr := data.NewSettingsRepo(db)
	cached := entitlement.CatalogMaster(ctx, sr)
	seen, err := catalogpull.ModeSeen(ctx, sr, cached)
	if err != nil {
		logging.L().Warnf("cloudsync: catalogue mode: %v", err)
		return false
	}
	switch {
	case cached == entitlement.CatalogMasterAdopting:
		return adoptCloudCatalog(ctx, cfg, db, hooks, seen)
	case cached == entitlement.CatalogMasterCloud && seen == catalogpull.ModeAdopting:
		// The complete answer was lost but the cloud flipped: finish as a 200
		// would have, then sync as a cloud store.
		if err := catalogpull.FinishAdoption(ctx, db); err != nil {
			logging.L().Warnf("cloudsync: finish the catalogue adoption: %v", err)
			return false
		}
		return pullCloudMode(ctx, cfg, db, hooks, catalogpull.ModeCloud) || true
	case cached == entitlement.CatalogMasterCloud:
		return pullCloudMode(ctx, cfg, db, hooks, seen)
	case seen == catalogpull.ModeCloud:
		return handoverCloudCatalog(ctx, cfg, db, hooks)
	case seen == catalogpull.ModeAdopting:
		return abortCatalogAdoption(ctx, cfg, db, hooks)
	}
	return false
}

// catalogOptions are the till-side rules a catalogue apply needs.
func catalogOptions(hooks Hooks) catalogpull.Options {
	return catalogpull.Options{
		ItemInLiveBasket:  hooks.CatalogItemInLiveBasket,
		TaxRateRefused:    hooks.CatalogTaxRateRefused,
		TakeawayRateMoved: hooks.CatalogTakeawayRateMoved, TakeawayChargeChanged: hooks.CatalogTakeawayChargeChanged,
		ItemPhotoReplaced: hooks.CatalogItemPhotoReplaced,
	}
}

// reportCatalogStop logs a stop the feed, an upload or an adoption answered
// and feeds the refusal counter: only a 401 with an envelope code counts
// (ADR-0222); a 401/403 warns once per process.
func reportCatalogStop(what string, status int, code string) {
	reportRefusal("catalog", status, code)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden && code == "device_credential_required":
		if catalogAuthWarned.CompareAndSwap(false, true) {
			logging.L().Warnf("cloudsync: catalogue %s refused (%d %s): this till's cloud credential is not accepted; the till's copy stands until it is re-enrolled", what, status, code)
		} else {
			logging.L().Infof("cloudsync: catalogue %s still refused (%d %s)", what, status, code)
		}
	case code != "":
		catalogAuthWarned.Store(false)
		logging.L().Infof("cloudsync: catalogue %s not served now (%d %s); the till's copy stands", what, status, code)
	}
}

// adoptCloudCatalog runs the adoption upload (ADR-0162 §6, ut-docs#7443): it
// starts a run when this till has not (seen != adopting), uploads, and once
// the cloud accepted complete uploads the outbox and pulls from 0 in the same
// tick.
func adoptCloudCatalog(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks, seen string) bool {
	if seen != catalogpull.ModeAdopting {
		if err := catalogpull.StartAdoption(ctx, db); err != nil {
			logging.L().Warnf("cloudsync: start the catalogue adoption: %v", err)
			return false
		}
	}
	m := enroll.Effective(cfg).Marketplace
	up, complete := catalogpull.NewHTTPAdopter(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken)
	res, err := catalogpull.Adopt(ctx, db, up, complete, catalogOptions(hooks))
	if err != nil {
		logging.L().Warnf("cloudsync: catalogue adoption stopped (kept what was answered; resumed on the next check-in): %v", err)
	}
	if res.Stopped != "" {
		reportCatalogStop("adoption", res.StopStatus, res.Stopped)
	} else if err == nil {
		catalogAuthWarned.Store(false)
	}
	if res.Sent > 0 {
		logging.L().Infof("cloudsync: catalogue adoption: %d rows sent, %d created, %d linked, %d refused, %d to send again", res.Sent, res.Created, res.Linked, res.Refused, res.Retried)
	}
	if res.Stopped == "catalog_master_till" && res.StopStatus == http.StatusConflict {
		// A8: the store is till-master: handover rule, not a silent abort.
		return abortCatalogAdoption(ctx, cfg, db, hooks) || res.Changed
	}
	if res.Completed {
		pullCloudMode(ctx, cfg, db, hooks, catalogpull.ModeCloud)
		return true
	}
	return res.Changed
}

// abortCatalogAdoption ends an adoption the store did not go through with
// (contract 1.4.0 A8): the feed's final pull runs until the feed answers 409
// catalog_master_till (at once when the cloud never mastered the store), then
// the outbox is dropped; pending till edits survive the pull, as in the plain
// handover.
func abortCatalogAdoption(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks) bool {
	m := enroll.Effective(cfg).Marketplace
	fetch := catalogpull.NewHTTPFetcher(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken)
	hr, err := catalogpull.AbortAdoption(ctx, db, fetch, catalogOptions(hooks))
	if err != nil {
		logging.L().Warnf("cloudsync: stop the catalogue adoption (kept as it was; retried on the next check-in): %v", err)
	}
	if !hr.Finished && hr.Pull.Stopped != "" {
		reportCatalogStop("adoption final pull", hr.Pull.StopStatus, hr.Pull.Stopped)
	}
	return hr.Pull.Changed
}

// handoverCloudCatalog is the plan-lapse handover (ut-docs#7443): a last pull
// of the feed, then the till is master again.
func handoverCloudCatalog(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks) bool {
	m := enroll.Effective(cfg).Marketplace
	fetch := catalogpull.NewHTTPFetcher(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken)
	hr, err := catalogpull.Handover(ctx, db, fetch, catalogOptions(hooks))
	if err != nil {
		logging.L().Warnf("cloudsync: catalogue handover stopped (kept as it was; retried on the next check-in): %v", err)
	}
	if !hr.Finished && hr.Pull.Stopped != "" {
		reportCatalogStop("handover pull", hr.Pull.StopStatus, hr.Pull.Stopped)
	}
	return hr.Pull.Changed
}

// pullCloudMode uploads the till's own catalogue edits (ADR-0162 §5,
// ut-docs#4464) and then runs the cloud catalogue pull (§4, ut-docs#4463;
// internal/catalogpull) of a cloud-master store. A 409 catalog_master_till
// from either is the handover signal (contract 1.4.0): the store went back to
// till while this till still cached cloud, so the handover runs in the same
// tick.
func pullCloudMode(ctx context.Context, cfg *config.Config, db *sql.DB, hooks Hooks, seen string) bool {
	sr := data.NewSettingsRepo(db)
	if seen != catalogpull.ModeCloud {
		if err := sr.Set(ctx, catalogpull.KeyModeSeen, catalogpull.ModeCloud); err != nil {
			logging.L().Warnf("cloudsync: record the catalogue mode: %v", err)
		}
	}
	m := enroll.Effective(cfg).Marketplace
	opt := catalogOptions(hooks)
	// Upload first, then pull (ADR-0162 §4/§5, ut-docs#4464): the till's
	// own edits reach the cloud's conflict test before the feed could bring
	// a newer cloud value over them (the pull also leaves a pending field
	// alone when the upload could not run).
	uploaded, pushStop := pushCloudCatalog(ctx, db, catalogpull.NewHTTPPoster(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken), opt)
	if pushStop == "catalog_master_till" {
		return handoverCloudCatalog(ctx, cfg, db, hooks) || uploaded
	}
	fetch := catalogpull.NewHTTPFetcher(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken)
	res, err := catalogpull.Run(ctx, db, fetch, opt)
	if err != nil {
		logging.L().Warnf("cloudsync: catalogue pull stopped (kept what was applied; retried on the next check-in): %v", err)
	}
	reportRefusal("catalog", res.StopStatus, res.Stopped) // ADR-0222: only a 401 with an envelope code counts
	switch {
	case res.StopStatus == http.StatusUnauthorized || res.StopStatus == http.StatusForbidden:
		// Every tick would answer the same until the device is re-enrolled:
		// warn once per process, then quietly.
		if catalogAuthWarned.CompareAndSwap(false, true) {
			logging.L().Warnf("cloudsync: catalogue pull refused (%d %s): this till's cloud credential is not accepted; the till's copy stands until it is re-enrolled", res.StopStatus, res.Stopped)
		} else {
			logging.L().Infof("cloudsync: catalogue pull still refused (%d %s)", res.StopStatus, res.Stopped)
		}
	case res.Stopped != "":
		catalogAuthWarned.Store(false)
		logging.L().Infof("cloudsync: catalogue pull not served now (%s); the till's copy stands", res.Stopped)
	}
	if res.Stopped == "" && err == nil {
		catalogAuthWarned.Store(false) // accepted again: warn on the next refusal
		// ut-docs#4493: tell the cloud which rows the till refused, when
		// that set changed — only after a pull the feed served, so a
		// stopped or failing feed adds no extra request.
		scope := m.StoreID + "\n" + m.EndpointURL
		reportCatalogApplyFailures(ctx, db, scope, catalogpull.NewHTTPReporter(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken))
	}
	if res.Stopped == "catalog_master_till" {
		return handoverCloudCatalog(ctx, cfg, db, hooks) || uploaded
	}
	if res.Done && err == nil {
		// The first pull of a joined till reached the feed's end: the join's
		// "Syncing your shop" state ends (ut-docs#5098). Idempotent.
		sr := data.NewSettingsRepo(db)
		if v, ok, _ := sr.Get(ctx, catalogpull.KeyFirstPullDone); !ok || v != "1" {
			if serr := sr.Set(ctx, catalogpull.KeyFirstPullDone, "1"); serr != nil {
				logging.L().Warnf("cloudsync: record the finished first catalogue pull: %v", serr)
			}
		}
	}
	if res.Applied > 0 || res.Refused > 0 || res.Pruned > 0 {
		logging.L().Infof("cloudsync: catalogue pull: %d applied, %d refused, %d skipped, %d pruned", res.Applied, res.Refused, res.Skipped, res.Pruned)
	}
	return res.Changed || uploaded
}

// pushCloudCatalog uploads the outbox and reports whether an answer changed
// the local catalogue and the stop code that ended the upload ("" = none). Errors are logged, never returned: the outbox stays
// and the next trigger re-sends it.
func pushCloudCatalog(ctx context.Context, db *sql.DB, post catalogpull.Poster, opt catalogpull.Options) (changed bool, stop string) {
	res, err := catalogpull.Push(ctx, db, post, opt)
	if err != nil {
		logging.L().Warnf("cloudsync: catalogue upload stopped (kept the rest; re-sent on the next check-in): %v", err)
	}
	if res.Stopped != "" {
		logging.L().Infof("cloudsync: catalogue upload not accepted now (%d %s); %d changes wait", res.StopStatus, res.Stopped, res.Pending)
	}
	if res.Sent > 0 {
		logging.L().Infof("cloudsync: catalogue upload: %d sent, %d accepted, %d replaced by the cloud's row, %d re-minted, %d waiting", res.Sent, res.Accepted, res.Conflicts, res.Rejected, res.Pending)
	}
	return res.Changed, res.Stopped
}

// reportCatalogApplyFailures sends the till's refused cloud rows
// (catalogpull.ReportFailures). Failures are logged, never returned: the
// stored fingerprint stays, so the next served pull retries.
func reportCatalogApplyFailures(ctx context.Context, db *sql.DB, scope string, post catalogpull.Reporter) {
	sent, err := catalogpull.ReportFailures(ctx, db, scope, post)
	var stop *catalogpull.ReportStopError
	var rej *catalogpull.ReportRejectedError
	switch {
	case errors.As(err, &rej):
		// The same body cannot succeed; ReportFailures holds it back until
		// the set changes. Warn once per process.
		if catalogReportRejectedWarned.CompareAndSwap(false, true) {
			logging.L().Warnf("cloudsync: catalogue apply-failures report refused (%d %s); not re-sent until the set changes", rej.Status, rej.Code)
		} else {
			logging.L().Infof("cloudsync: catalogue apply-failures report refused again (%d %s)", rej.Status, rej.Code)
		}
	case errors.As(err, &stop):
		// The credential or the store's state; the pull's own refusal
		// handling warns about that.
		logging.L().Infof("cloudsync: catalogue apply-failures report not accepted (%d %s)", stop.Status, stop.Code)
	case err != nil:
		if catalogReportWarned.CompareAndSwap(false, true) {
			logging.L().Warnf("cloudsync: catalogue apply-failures report failed (retried on the next check-in): %v", err)
		} else {
			logging.L().Infof("cloudsync: catalogue apply-failures report still failing: %v", err)
		}
	case sent:
		catalogReportWarned.Store(false)
		catalogReportRejectedWarned.Store(false)
		logging.L().Infof("cloudsync: catalogue apply-failures reported to the cloud")
	}
}
