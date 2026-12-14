package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// builtInReaderRef is the fixed reader_ref of the device's own reader row.
const builtInReaderRef = "device_own"

// ensureBuiltInReader makes sure the on-reader app (ADR-0235 Decision 2) has
// its built-in tap_to_pay row for every active tap payment entry. The row is
// the card tile's source: nothing else creates it, and a join replaces the
// database with the main till's copy (which carries the main's own reader
// rows, never this device's), so it runs on every read of the readers, not
// once at startup. Off the reader channel it does nothing.
func ensureBuiltInReader(ctx context.Context, d *common.Deps) {
	if !buildinfo.OnReaderApp() || d == nil || d.Db == nil {
		return
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return
	}
	repo := data.NewCardReaderRepo(d.Db)
	var rows []data.CardReader
	loaded := false
	for _, e := range entries {
		if _, isTap := tapEntry(ctx, d, e.EntryKey); !isTap {
			continue
		}
		if !loaded {
			if rows, err = repo.ListActive(ctx); err != nil {
				return
			}
			loaded = true
		}
		have := false
		for _, c := range rows {
			if c.MethodKey == e.EntryKey && c.Kind == data.CardReaderKindTapToPay {
				have = true
				break
			}
		}
		if have {
			continue
		}
		if _, err := repo.Create(ctx, data.CardReader{
			Name: httpx.T("en", "tender.card_reader_builtin"), MethodKey: e.EntryKey, PluginID: e.PluginID,
			ReaderRef: builtInReaderRef, Kind: data.CardReaderKindTapToPay,
			Transport: data.CardReaderTransportDeviceOwn, Source: data.CardReaderSourceDevice,
		}); err != nil {
			logging.L().Warnf("reader: could not create the built-in card reader row for %s: %v", e.EntryKey, err)
		}
	}
}
