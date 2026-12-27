package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/dayrecords"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscalexport"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// After each signed day closing the main till fetches the two export files of
// the signing service and puts them into the shop's cloud archive (ADR-0296
// decision 7, ut-docs#8977): the export of the closing, and the device's log.
// The log always comes back complete, so only its new entries are stored, and
// the complete one once a month. Nothing is kept on the till: a file is
// fetched, checked, uploaded and only then noted. Off the sale path, in its
// own loop: a download may take minutes and must not delay a closing.

const (
	fiscalExportIdle  = 10 * time.Minute
	fiscalExportAgain = time.Hour // after a failure: the files can be large
	// Every try sends the parts of a grown device log again, for ten years: after
	// 1, 3 and 9 hours it is tried once a day.
	fiscalExportSlowest = 24 * time.Hour
	fiscalExportBusy    = time.Minute // while something is being sold
	fiscalExportRound   = 40          // closings of one round, for a till that catches up
	fiscalExportFails   = 3           // failed closings that end a round
	fiscalExportAsk     = 10 * time.Second
	fiscalExportMax     = 1 << 30
	fiscalExportTemp    = "fiscal-export-"

	// How far back the window of a till's first closing starts. Every later one
	// starts at the closing before it.
	fiscalExportFirst = 35 * 24 * time.Hour
	// Entries this much older than the newest stored one are sent again, in
	// case the device wrote them late.
	fiscalExportOverlap = 48 * time.Hour
)

type fiscalExports struct {
	d     *common.Deps
	fetch func(ctx context.Context, signer string, dl plugins.Download, w io.Writer, limit int64) (int64, error)
	takes func(context.Context) (bool, error)
	send  func(ctx context.Context, kind string, p dayrecords.Package) error
	store func() string
	probe func(string) (diskspace.Usage, error)
	busy  func(context.Context) bool // something is being sold, or a closing runs

	// The device log's failures in a row, and when it is tried again.
	deviceFails int
	deviceNext  time.Time
}

// StartFiscalExports runs the loop; wg registers it with app.Run's drain.
func StartFiscalExports(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	x := &fiscalExports{d: d,
		fetch: func(ctx context.Context, signer string, dl plugins.Download, w io.Writer, limit int64) (int64, error) {
			return plugins.FetchFor(ctx, d.Db, signer, dl, w, limit)
		},
		takes: func(ctx context.Context) (bool, error) { return cloudsync.ArchiveTakesRecords(ctx, d.Cfg, d.Db) },
		send: func(ctx context.Context, kind string, p dayrecords.Package) error {
			return cloudsync.SendRecords(ctx, d.Cfg, kind, p)
		},
		store: func() string { return enroll.Effective(d.Cfg).Marketplace.StoreID },
		probe: diskspace.Probe,
		busy:  func(ctx context.Context) bool { return fiscalClosingRuns() || eodHeldBySale(ctx, d) },
	}
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.fiscalExports")
		defer wg.Done()
		x.removeLeftovers()
		for wait := 2 * time.Minute; ; wait = x.round(ctx, time.Now()) {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

// removeLeftovers deletes what a stop in the middle of a download left behind.
func (x *fiscalExports) removeLeftovers() {
	old, _ := filepath.Glob(filepath.Join(x.d.Cfg.DataDir, fiscalExportTemp+"*"))
	for _, f := range old {
		_ = os.Remove(f)
	}
}

// errSaleFirst: the export gives way to a sale. Not a failure.
var errSaleFirst = errors.New("a sale goes first")

// round fetches what is missing and says when to look again.
func (x *fiscalExports) round(ctx context.Context, now time.Time) time.Duration {
	acc, ok := signingAccount(ctx, x.d) // the main till only
	// A test account's files are no records of a shop: only a test shop sends them.
	if !ok || acc.Environment != fiscal.CloudEnvProduction && !entitlement.TestShop(ctx, x.d.Settings) {
		return fiscalExportIdle
	}
	signer, ok := signerFor(ctx, x.d, plugins.FiscalExportAskEvent)
	if !ok {
		return fiscalExportIdle
	}
	repo := data.NewFiscalExportRepo(x.d.Db)
	closings, err := repo.DayClosings(ctx, acc.Provider, acc.Environment)
	if err != nil {
		logging.L().Errorf("fiscal export: %v", err)
		return fiscalExportAgain
	}
	var due []data.DayClosing
	for _, c := range closings {
		if !c.Closing {
			due = append(due, c)
		}
	}
	if len(closings) == 0 || len(due) == 0 && closings[len(closings)-1].Device {
		return fiscalExportIdle
	}
	if x.busy(ctx) {
		return fiscalExportBusy
	}
	if takes, err := x.takes(ctx); err != nil || !takes {
		if err != nil {
			logging.L().Warnf("fiscal export: ask the archive (will retry): %v", err)
		}
		return fiscalExportAgain
	}
	// The newest first: an old closing whose file never comes must not hold
	// back the others.
	failed, sent := 0, 0
	for i := len(due) - 1; i >= 0 && failed < fiscalExportFails && sent < fiscalExportRound; i-- {
		if err := x.closing(ctx, repo, acc, signer, due[i], now); errors.Is(err, errSaleFirst) {
			return fiscalExportBusy
		} else if err != nil {
			logging.L().Warnf("fiscal export: closing %s (will retry): %v", due[i].Ref, err)
			failed++
			continue
		}
		sent++
	}
	if last := closings[len(closings)-1]; !last.Device && now.Before(x.deviceNext) {
		failed++ // still waiting
	} else if !last.Device {
		if err := x.device(ctx, repo, acc, signer, last, now); errors.Is(err, errSaleFirst) {
			return fiscalExportBusy
		} else if err != nil {
			logging.L().Warnf("fiscal export: device log after %s (will retry): %v", last.Ref, err)
			failed++
			wait := fiscalExportAgain
			for range min(x.deviceFails, 3) {
				wait *= 3
			}
			x.deviceFails++
			x.deviceNext = now.Add(min(wait, fiscalExportSlowest))
		} else {
			sent++
			x.deviceFails, x.deviceNext = 0, time.Time{}
		}
	}
	if sent > 0 {
		logging.L().Infof("fiscal export: %d files stored in the archive", sent)
	}
	if failed > 0 {
		return fiscalExportAgain
	}
	return fiscalExportIdle
}

// closing stores the export of one day closing.
func (x *fiscalExports) closing(ctx context.Context, repo *data.FiscalExportRepo, acc fiscal.CloudAccount, signer string, c data.DayClosing, now time.Time) error {
	from := c.At.Add(-fiscalExportFirst)
	if !c.Previous.IsZero() {
		from = c.Previous.Add(time.Second)
	}
	info := x.info(c, fiscalexport.KindClosing, "closing-export.zip")
	info.Content = fiscalexport.ContentClosing
	info.From, info.To = stampUTC(from), stampUTC(c.At.Add(2*time.Minute))
	f, size, err := x.download(ctx, signer, "closing", info.From, info.To)
	if err != nil {
		return err
	}
	defer dropTemp(f)
	if _, err := fiscalexport.Closings(f, size); err != nil {
		return err
	}
	if err := x.upload(ctx, info, f, size); err != nil {
		return err
	}
	return repo.RecordClosing(ctx, acc.Provider, acc.Environment, c, now)
}

// device stores what is new in the device's log, or all of it once a month and
// for a device the archive does not know.
func (x *fiscalExports) device(ctx context.Context, repo *data.FiscalExportRepo, acc fiscal.CloudAccount, signer string, c data.DayClosing, now time.Time) error {
	have, err := repo.DeviceLog(ctx, acc.Provider, acc.Environment, c.QueueID)
	if err != nil {
		return err
	}
	info := x.info(c, fiscalexport.KindDevice, "device-log.tar")
	f, size, err := x.download(ctx, signer, "device", stampUTC(c.At.Add(-fiscalExportFirst)), stampUTC(c.At.Add(2*time.Minute)))
	if err != nil {
		return err
	}
	defer dropTemp(f)
	log, err := fiscalexport.ScanLog(io.NewSectionReader(f, 0, size))
	if err != nil {
		return err
	}
	info.Content = fiscalexport.ContentWhole
	// An entry dated in the future must not hide the real ones that follow.
	newest := min(log.Newest, now.Unix())
	whole := have.LastWhole.IsZero() || log.Oldest > have.Newest || monthOf(have.LastWhole) != monthOf(now)
	if !whole {
		part, err := x.temp()
		if err != nil {
			return err
		}
		defer dropTemp(part)
		since := have.Newest - int64(fiscalExportOverlap/time.Second)
		if _, err := fiscalexport.NewEntries(x.roomy(part), io.NewSectionReader(f, 0, size), since); err != nil {
			return err
		}
		if size, err = part.Seek(0, io.SeekEnd); err != nil {
			return err
		}
		f, info.Content = part, fiscalexport.ContentNew
		if log, err = fiscalexport.ScanLog(io.NewSectionReader(f, 0, size)); err != nil {
			return err
		}
	}
	info.LogOldest, info.LogLast = log.Oldest, log.Newest
	if err := x.upload(ctx, info, f, size); err != nil {
		return err
	}
	return repo.RecordDevice(ctx, acc.Provider, acc.Environment, c, whole, newest, now)
}

func (x *fiscalExports) info(c data.DayClosing, kind, name string) fiscalexport.Info {
	return fiscalexport.Info{StoreID: x.store(), Day: c.At.Local().Format(time.DateOnly), Kind: kind, Name: name, ClosingRef: c.Ref, ClosingNo: c.No}
}

func (x *fiscalExports) upload(ctx context.Context, info fiscalexport.Info, f *os.File, size int64) error {
	return fiscalexport.Pack(info, f, size, func(p dayrecords.Package) error {
		var err error
		for range 3 { // one lost connection must not cost all parts again
			if err = x.send(ctx, info.Kind, p); err == nil || errors.Is(err, cloudsync.ErrRecordsRefused) || ctx.Err() != nil {
				break
			}
		}
		return err
	})
}

// download asks the signer how to get the export and fetches it into a file.
// The signer's answer holds the account's secret: it goes into no log.
func (x *fiscalExports) download(ctx context.Context, signer, export, from, to string) (*os.File, int64, error) {
	if x.busy(ctx) {
		return nil, 0, errSaleFirst
	}
	if err := x.room(0); err != nil {
		return nil, 0, err
	}
	askCtx, cancel := context.WithTimeout(ctx, fiscalExportAsk)
	defer cancel()
	raw, answered, err := plugins.SharedBus(x.d.Db).AskPlugin(askCtx, signer, plugins.FiscalExportAskEvent, map[string]string{"export": export, "from": from, "to": to})
	var in struct {
		Status  string           `json:"status"`
		Request plugins.Download `json:"request"`
	}
	if err != nil || !answered || json.Unmarshal(raw, &in) != nil || in.Status != "ready" || in.Request.URL == "" {
		return nil, 0, fmt.Errorf("the signer does not say how to get the %s export (status %.20q)", export, in.Status)
	}
	f, err := x.temp()
	if err != nil {
		return nil, 0, err
	}
	fetchCtx, done := giveWay(ctx)
	n, err := x.fetch(fetchCtx, signer, in.Request, x.roomy(f), fiscalExportMax)
	if done() {
		err = errSaleFirst
	}
	if err == nil && n == 0 {
		err = errors.New("the service has no file yet")
	}
	if err != nil {
		dropTemp(f)
		return nil, 0, err
	}
	return f, n, nil
}

// temp is a file in the till's own data folder: the system's temporary folder
// may be in memory, and a device log can be larger than that.
func (x *fiscalExports) temp() (*os.File, error) {
	f, err := os.CreateTemp(x.d.Cfg.DataDir, fiscalExportTemp+"*")
	if err != nil {
		return nil, fmt.Errorf("fiscal export: %w", err)
	}
	return f, nil
}

// giveWay ends the download as soon as a sale waits for its signature: the
// service may do one thing at a time, and an export takes longer than the till
// waits (ut-docs#9002). Whether the service then stops too is not known, so
// sales wait longer until then and for a moment after. done says whether a sale
// ended it.
func giveWay(ctx context.Context) (context.Context, func() bool) {
	ctx, cancel := context.WithCancelCause(ctx)
	fiscalExportUntil.Store(math.MaxInt64)
	stopped := make(chan struct{})
	go func() {
		defer logging.RecoverAndLog("pages.fiscalExports.giveWay")
		defer close(stopped)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if fiscalAsks.Load() > 0 {
					cancel(errSaleFirst)
					return
				}
			}
		}
	}()
	return ctx, func() bool {
		cancel(nil)
		<-stopped
		sale := errors.Is(context.Cause(ctx), errSaleFirst)
		until := int64(0)
		if sale {
			until = time.Now().Add(fiscalClosingWait).UnixNano()
		}
		fiscalExportUntil.Store(until)
		return sale
	}
}

// room fails when n more bytes would leave less free space than the till needs:
// a full disk stops sales. A platform that cannot tell has no limit here.
func (x *fiscalExports) room(n int) error {
	u, err := x.probe(x.d.Cfg.DataDir)
	switch {
	case errors.Is(err, diskspace.ErrUnsupported):
		return nil
	case err != nil:
		return fmt.Errorf("free space on the till: %w", err)
	}
	if u.Free < uint64(n) || diskspace.Low(diskspace.Usage{Free: u.Free - uint64(n), Total: u.Total}) {
		return errors.New("too little free space on the till")
	}
	return nil
}

// roomy writes to w and asks for room before every write.
func (x *fiscalExports) roomy(w io.Writer) io.Writer { return roomyWriter{w, x} }

type roomyWriter struct {
	w io.Writer
	x *fiscalExports
}

func (r roomyWriter) Write(p []byte) (int, error) {
	if err := r.x.room(len(p)); err != nil {
		return 0, err
	}
	return r.w.Write(p)
}

func dropTemp(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

func stampUTC(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func monthOf(t time.Time) string { return t.Local().Format("2006-01") }
