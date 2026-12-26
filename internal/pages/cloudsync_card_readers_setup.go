package pages

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// This till's card readers from my. (ut-docs#8963): the actions of Settings >
// Payments > Card readers, for one till. An address, a key or a pairing code
// never travels here: those are the plugin's own settings and sealed actions
// (shop-config-v1). A reader is added only when the provider lists it now.

func readerRefusal(key string, args ...any) error {
	msg := httpx.T("en", key)
	if len(args) > 0 {
		msg = fmt.Sprintf(msg, args...)
	}
	return &cloudsync.ReasonError{Key: key, Message: msg}
}

// readerRepoRefusal says a repository refusal in the page's own words.
func readerRepoRefusal(err error) error {
	switch {
	case errors.Is(err, data.ErrCardReaderName):
		return readerRefusal("card_reader.settings.err_name")
	case errors.Is(err, data.ErrCardReaderRef), errors.Is(err, data.ErrCardReaderKind):
		return readerRefusal("card_reader.settings.err_ref")
	case errors.Is(err, data.ErrCardReaderLimit):
		return readerRefusal("card_reader.settings.limit_reached", data.MaxActiveCardReaders)
	}
	return err
}

func cloudAddCardReader(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if buildinfo.OnReaderApp() { // ADR-0235: its own reader is the only one
		return "", readerRefusal("card_reader.settings.err_ref")
	}
	external, ok := p.Bool("external")
	if !ok {
		return "", errors.New("bad external")
	}
	if external != nil && *external {
		return cloudAddExternalTerminal(ctx, d, p.ID("name"))
	}
	ref, method := p.ID("reader_ref"), readersMethod(ctx, d, p.ID("method_key"))
	if !cardreaders.IsReaderID(ref) || method == "" {
		return "", readerRefusal("card_reader.settings.err_ref")
	}
	repo := data.NewCardReaderRepo(d.Db)
	if c, err := repo.GetByRef(ctx, method, ref); err == nil && c.RemovedAt == "" {
		return "card reader " + c.Name + " added", nil // a redelivery
	}
	res := findReaders(ctx, d, method, false)
	if !res.Ran {
		return "", readerRefusal("card_reader.settings.find_failed")
	}
	if res.Answer.Error != "" {
		return "", readerRefusal("card_reader.settings.find_err." + res.Answer.Error)
	}
	for _, r := range res.Answer.Readers {
		if r.ID != ref {
			continue
		}
		mode := res.Mode
		if mode == "" {
			mode = readerModeOf(r)
		}
		c, added, err := addFoundReader(ctx, d, res.MethodKey, res.PluginID, mode, r)
		if err != nil {
			return "", readerRepoRefusal(err)
		}
		if added {
			cardreaders.SharedCache().Reset()
			auditCloudDirective(ctx, d, "card_reader", c.ID, "card_reader_added", map[string]any{"method": c.MethodKey, "name": c.Name, "kind": c.Kind, "source": data.CardReaderSourceManual, "found": true})
		}
		return "card reader " + c.Name + " added", nil
	}
	return "", readerRefusal("card_reader.settings.err_ref")
}

// cloudAddExternalTerminal adds the shop's own unconnected terminal
// (ADR-0205 §7).
func cloudAddExternalTerminal(ctx context.Context, d *common.Deps, name string) (string, error) {
	repo := data.NewCardReaderRepo(d.Db)
	have, err := repo.ListActiveByMethod(ctx, data.PaymentMethodCardExternal)
	if err != nil {
		return "", err
	}
	for _, c := range have {
		if c.Name == name { // a redelivery
			return "card reader " + c.Name + " added", nil
		}
	}
	c, err := repo.Create(ctx, data.CardReader{Name: name, MethodKey: data.PaymentMethodCardExternal, Kind: data.CardReaderKindExternal})
	if err != nil {
		return "", readerRepoRefusal(err)
	}
	cardreaders.SharedCache().Reset()
	auditCloudDirective(ctx, d, "card_reader", c.ID, "card_reader_added", map[string]any{"method": c.MethodKey, "name": c.Name, "kind": c.Kind, "source": data.CardReaderSourceManual})
	return "card reader " + c.Name + " added", nil
}

// cloudChangeCardReader changes what the payload carries: the name, the place
// in the list (0 = first, so a redelivery moves nothing) and whether the
// self-order kiosk uses it.
func cloudChangeCardReader(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	name, ok1 := p.Str("name")
	position, ok2 := p.Int("position")
	kiosk, ok3 := p.Bool("kiosk_default")
	if !ok1 || !ok2 || !ok3 {
		return "", errors.New("bad payload")
	}
	if name == nil && position == nil && kiosk == nil {
		return "", errors.New("nothing to change")
	}
	id := p.ID("reader_id")
	repo := data.NewCardReaderRepo(d.Db)
	c, err := repo.Get(ctx, id)
	if err != nil || c.RemovedAt != "" {
		return "", readerGone(err)
	}
	changed := map[string]any{"was": c.Name}
	if name != nil {
		changed["name"] = *name
		if err := repo.Rename(ctx, id, *name); err != nil {
			return "", readerRepoRefusal(err)
		}
	}
	if kiosk != nil {
		changed["kiosk_default"] = *kiosk
		if err := repo.SetUnattendedDefault(ctx, id, *kiosk); err != nil {
			return "", readerRepoRefusal(err)
		}
	}
	if position != nil {
		changed["position"] = *position
		if err := moveCardReaderTo(ctx, repo, id, int(*position)); err != nil {
			return "", err
		}
	}
	auditCloudDirective(ctx, d, "card_reader", id, "card_reader_changed", changed)
	return "card reader saved", nil
}

func moveCardReaderTo(ctx context.Context, repo *data.CardReaderRepo, id string, to int) error {
	rows, err := repo.ListActive(ctx)
	if err != nil {
		return err
	}
	at := 0
	for i, c := range rows {
		if c.ID == id {
			at = i
		}
	}
	for to = min(max(to, 0), len(rows)-1); at != to; {
		dir := 1
		if at > to {
			dir = -1
		}
		if err := repo.Move(ctx, id, dir); err != nil {
			return err
		}
		at += dir
	}
	return nil
}

func readerGone(err error) error {
	if err != nil && !errors.Is(err, data.ErrCardReaderNotFound) {
		return err
	}
	return readerRefusal("cardreadersetup.error.gone")
}

func cloudRemoveCardReader(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	id := p.ID("reader_id")
	repo := data.NewCardReaderRepo(d.Db).OnSettingsChanged(func() { bumpPluginSettings(d) })
	c, err := repo.Get(ctx, id)
	if err != nil {
		return "", readerGone(err)
	}
	if c.RemovedAt != "" { // a redelivery
		return "card reader " + c.Name + " removed", nil
	}
	if readerNeededByAPayment(d, id) {
		return "", readerRefusal("card_reader.settings.err_in_use")
	}
	cleared, err := repo.SoftRemove(ctx, id)
	if err != nil {
		return "", err
	}
	cardreaders.SharedCache().Reset()
	auditCloudDirective(ctx, d, "card_reader", id, "card_reader_removed", map[string]any{"legacy_setting_cleared": cleared})
	return "card reader " + c.Name + " removed", nil
}

type foundCardReader struct {
	Ref        string `json:"ref"`
	Name       string `json:"name"`
	DeviceType string `json:"device_type"`
	Status     string `json:"status"`
	Added      bool   `json:"added"`
}

// cardReaderSearchReport is the last search my. asked for. Error is one of
// the known list codes, "unreachable" or "no_plugin"; Found is null then, so
// a failure never reads as "none".
type cardReaderSearchReport struct {
	State  string            `json:"state"`
	At     string            `json:"at"`
	Method string            `json:"method"`
	Error  string            `json:"error"`
	Found  []foundCardReader `json:"found"`
}

var cardReaderSearch struct {
	sync.Mutex
	last *cardReaderSearchReport
}

// cloudFindCardReaders asks the provider in the background: the check-in must
// not wait for it. Unlike the button on the till it never adds a reader.
func cloudFindCardReaders(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	want := p.ID("method_key")
	cardReaderSearch.Lock()
	defer cardReaderSearch.Unlock()
	if cardReaderSearch.last != nil && cardReaderSearch.last.State == "searching" {
		return "search already running", nil
	}
	start := &cardReaderSearchReport{State: "searching", At: time.Now().UTC().Format(time.RFC3339), Method: want}
	cardReaderSearch.last = start
	bg := context.WithoutCancel(ctx)
	d.AsyncWork.Add(1)
	go func() {
		defer d.AsyncWork.Done()
		defer logging.RecoverAndLog("cloudsync.findCardReaders")
		res := &cardReaderSearchReport{State: "failed", Method: want, Error: "unknown"}
		defer func() {
			res.At = time.Now().UTC().Format(time.RFC3339)
			cardReaderSearch.Lock()
			cardReaderSearch.last = res
			cardReaderSearch.Unlock()
			select { // my. shows the list now, not at the next tick
			case d.CloudSyncNow <- struct{}{}:
			default:
			}
		}()
		found := foundView(bg, d, findReaders(bg, d, readersMethod(bg, d, want), false), false)
		if found.MethodKey != "" {
			res.Method = found.MethodKey
		}
		switch {
		case found.MethodKey == "":
			res.Error = "no_plugin"
		case !found.Ran:
			res.Error = "unreachable"
		case found.Err != "":
			res.Error = found.Err
		default:
			res.State, res.Error, res.Found = "done", "", []foundCardReader{}
			for _, r := range found.Rows {
				res.Found = append(res.Found, foundCardReader{Ref: r.ID, Name: r.Label, DeviceType: r.DeviceType, Status: r.Status, Added: r.Already})
			}
		}
	}()
	return "search started", nil
}

type reportedCardReader struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Method       string `json:"method"`
	Provider     string `json:"provider"`
	Kind         string `json:"kind"`
	KioskDefault bool   `json:"kiosk_default"`
	KioskAllowed bool   `json:"kiosk_allowed"`
	NeedsUpdate  bool   `json:"needs_update"`
}

type reportedReaderProvider struct {
	Method string `json:"method"`
	Name   string `json:"name"`
}

type cardReaderSetupReport struct {
	// Fixed: the reader app's own reader is the only one.
	Fixed   bool                 `json:"fixed"`
	Max     int                  `json:"max"`
	Readers []reportedCardReader `json:"readers"`
	// Providers can list their readers (Find readers).
	Providers []reportedReaderProvider `json:"providers"`
	Search    *cardReaderSearchReport  `json:"search"`
}

// remoteCardReaderSetupReport is this till's `card_reader_setup`: names and
// kinds, no address, serial number or key. Reads only the database.
func remoteCardReaderSetupReport(ctx context.Context, d *common.Deps) any {
	view, err := buildReaderSettings(ctx, d)
	if err != nil {
		logging.L().Warnf("cloudsync: card reader report: %v", err)
		return nil
	}
	rep := cardReaderSetupReport{Fixed: buildinfo.OnReaderApp(), Max: view.Max, Readers: []reportedCardReader{}, Providers: []reportedReaderProvider{}}
	for _, r := range view.Rows {
		rep.Readers = append(rep.Readers, reportedCardReader{
			ID: r.ID, Name: r.Name, Method: r.MethodKey, Provider: strings.TrimSpace(r.PluginName), Kind: r.Kind,
			KioskDefault: r.UnattendedDefault, KioskAllowed: r.UnattendedAllowed, NeedsUpdate: r.NeedsUpdate,
		})
	}
	if entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx); err != nil {
		logging.L().Warnf("cloudsync: card reader report: %v", err)
		return nil
	} else {
		for _, e := range entries {
			if ok, err := data.NewPluginRepo(d.Db).HasActiveHook(ctx, e.PluginID, readersHook(e.EntryKey)); err == nil && ok {
				rep.Providers = append(rep.Providers, reportedReaderProvider{Method: e.EntryKey, Name: e.PluginName})
			}
		}
	}
	cardReaderSearch.Lock()
	defer cardReaderSearch.Unlock()
	rep.Search = cardReaderSearch.last
	return rep
}
