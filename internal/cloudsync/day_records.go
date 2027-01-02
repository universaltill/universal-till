package cloudsync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/dayrecords"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/handover"
	"github.com/universaltill/universal-till/internal/logging"
)

// Till-side sender of the daily package of till and signature records
// (ADR-0296, ut-docs#8977): the shop's cloud archive gets one package per
// finished sales day, from the main till only, because it holds the sales of
// every till. The cloud decides: nothing is built or sent unless it says that
// it takes this shop's packages. Independent of the report retention mode.
// Best-effort and off the sale path (ADR-0003); a day not sent stays due.

const (
	// dayRecordsBatch bounds what one round sends for a till that catches up;
	// dayRecordsLook how many due days it looks at: more, so that days the
	// cloud cannot take never hold back the ones after them.
	dayRecordsBatch = 10
	dayRecordsLook  = 1000
	// dayRecordsRecheckDays: these last days are built again each round, so a
	// late signature or void goes up as a new version of its day.
	dayRecordsRecheckDays = 14
	// dayRecordsMaxBytes stays under the cloud's 8 MiB for one upload.
	dayRecordsMaxBytes = 7_500_000
)

var (
	// dayRecordsIntervalNS throttles to one round per hour; atomic so tests
	// can override it while Start's goroutine reads it.
	dayRecordsIntervalNS atomic.Int64
	// dayRecordsLastNS is the UnixNano start of the last round (0 = never).
	dayRecordsLastNS atomic.Int64
)

func init() { dayRecordsIntervalNS.Store(int64(time.Hour)) }

// pushDayRecords runs one round. Called from every Tick; never returns an
// error: every failure is logged and a later round tries again.
func pushDayRecords(ctx context.Context, cfg *config.Config, db *sql.DB) {
	now := time.Now()
	last := dayRecordsLastNS.Load()
	if last != 0 && now.UnixNano()-last < dayRecordsIntervalNS.Load() {
		return
	}
	if !dayRecordsLastNS.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	if err := sendDayRecords(ctx, cfg, db, now); err != nil {
		logging.L().Warnf("cloudsync: day records (will retry): %v", err)
	}
}

func sendDayRecords(ctx context.Context, cfg *config.Config, db *sql.DB, now time.Time) error {
	repo := data.NewDayRecordsRepo(db)
	if signed, err := repo.HasSignedSales(ctx); err != nil || !signed {
		return err
	}
	takes, own, err := askArchive(ctx, cfg, db)
	if err != nil || !takes {
		return err
	}
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	today := now.Format(time.DateOnly)
	before := today
	if len(own) > 0 { // a former main till: also today, if that was its last day
		before = now.AddDate(0, 0, 1).Format(time.DateOnly)
	}
	days, err := repo.DueDays(ctx, before, now.AddDate(0, 0, -dayRecordsRecheckDays).Format(time.DateOnly), dayRecordsLook)
	if err != nil {
		return err
	}
	sent := 0
	for _, day := range days {
		if len(own) > 0 && !slices.ContainsFunc(own, func(s daySpan) bool { return s.From <= day && day <= s.To && (day < today || day == s.To) }) {
			continue
		}
		ok, err := sendDay(ctx, cfg, repo, storeID, day)
		if err != nil {
			return fmt.Errorf("%s: %w", day, err)
		}
		if ok {
			sent++
		}
		if sent == dayRecordsBatch {
			break
		}
	}
	if sent > 0 {
		logging.L().Infof("cloudsync: day records uploaded (%d)", sent)
	}
	return nil
}

// sendDay sends one day if it changed. An error ends the round; a day the
// cloud can never take in this form is logged and passed over.
func sendDay(ctx context.Context, cfg *config.Config, repo *data.DayRecordsRepo, storeID, day string) (bool, error) {
	readAt := time.Now() // before the read: a change during it stays due
	records, err := repo.Read(ctx, day)
	if err != nil {
		return false, err
	}
	pkg, err := dayrecords.Build(storeID, records)
	if err != nil {
		return false, err
	}
	held, uploaded, err := repo.Upload(ctx, day)
	if err != nil {
		return false, err
	}
	if uploaded && held.SHA256 == pkg.SHA256 {
		return false, repo.RecordUpload(ctx, day, held, readAt)
	}
	if uploaded && pkg.Sales < held.Sales {
		// Sales are never deleted: fewer than before means this till lost data
		// (an old backup). The archive has the better copy.
		logging.L().Warnf("cloudsync: day records %s: %d sales here, %d in the archive: not sent", day, pkg.Sales, held.Sales)
		return false, nil
	}
	if err := SendRecords(ctx, cfg, dayrecords.Kind, pkg); errors.Is(err, ErrRecordsRefused) {
		logging.L().Errorf("cloudsync: day records %s stay on this till: %v", day, err)
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, repo.RecordUpload(ctx, day, data.DayRecordUpload{SHA256: pkg.SHA256, Sales: pkg.Sales}, readAt)
}

// dayRecordsWanted asks the cloud whether it takes this shop's packages. A
// cloud that does not know them yet does not say so: no.
func dayRecordsWanted(ctx context.Context, cfg *config.Config) (bool, []daySpan, error) {
	m := enroll.Effective(cfg).Marketplace
	u := strings.TrimRight(m.EndpointURL, "/") + reportArchivePath + "?store_id=" + url.QueryEscape(m.StoreID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.MerchantToken)
	resp, err := httpClient.Do(req)
	if err != nil {
		return false, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return false, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return false, nil, &statusError{Path: reportArchivePath, StatusCode: resp.StatusCode}
	}
	var answer struct {
		Data struct {
			DayRecords struct {
				Enabled bool      `json:"enabled"`
				OwnDays []daySpan `json:"own_days"`
			} `json:"day_records"`
		} `json:"data"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&answer); err != nil {
		return false, nil, fmt.Errorf("read the archive's answer: %w", err)
	}
	return answer.Data.DayRecords.Enabled, answer.Data.DayRecords.OwnDays, nil
}

// daySpan is a range of sales days, both ends included.
type daySpan struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// askArchive says whether this till may send its day packages now. own is set
// for a former main till: only the days on which it was the main till, as the
// cloud's own record says. A till that follows another one may send them only when it
// still holds its own sales (handover.SettingWasMain).
func askArchive(ctx context.Context, cfg *config.Config, db *sql.DB) (takes bool, own []daySpan, err error) {
	settings := data.NewSettingsRepo(db)
	primary, _, err := settings.Get(ctx, "sync.primary_url")
	if err != nil {
		return false, nil, err
	}
	joined := strings.TrimSpace(primary) != ""
	if joined {
		mark, _, err := settings.Get(ctx, handover.SettingWasMain)
		if err != nil || mark == "" {
			return false, nil, err
		}
		if id, _, err := settings.Get(ctx, "marketplace.device_id"); err != nil || id != mark {
			return false, nil, err
		}
	}
	if _, replaced := enroll.ReplacedState(ctx, settings); replaced {
		return false, nil, nil
	}
	takes, own, err = dayRecordsWanted(ctx, cfg)
	return takes && (!joined || len(own) > 0), own, err
}

// ErrRecordsRefused: the archive will never take this package as it is.
var ErrRecordsRefused = errors.New("the archive refused the records")

// ArchiveTakesRecords says whether this till may send packages now: it is the
// shop's main till, and the cloud takes this shop's packages.
func ArchiveTakesRecords(ctx context.Context, cfg *config.Config, db *sql.DB) (bool, error) {
	settings := data.NewSettingsRepo(db)
	if tillID, ok := reportArchiveTillID(ctx, settings); !ok || tillID != "" {
		return false, nil // a joined till: its sales are in the main till's package
	}
	if _, replaced := enroll.ReplacedState(ctx, settings); replaced {
		return false, nil
	}
	takes, _, err := dayRecordsWanted(ctx, cfg)
	return takes, err
}

// SendRecords uploads one package of kind.
func SendRecords(ctx context.Context, cfg *config.Config, kind string, pkg dayrecords.Package) error {
	content, err := pkg.Content()
	if err != nil {
		return err
	}
	if len(content) > dayRecordsMaxBytes {
		return fmt.Errorf("%w: %d bytes is too large", ErrRecordsRefused, len(content))
	}
	payload, err := json.Marshal(reportArchiveUpload{StoreID: enroll.Effective(cfg).Marketplace.StoreID, Kind: kind, Period: pkg.Period, Content: content})
	if err != nil {
		return err
	}
	_, err = post(ctx, cfg, reportArchivePath, payload)
	var se *statusError
	if errors.As(err, &se) && rejectedRollup(se.StatusCode) {
		return fmt.Errorf("%w (%d)", ErrRecordsRefused, se.StatusCode)
	}
	return err
}
