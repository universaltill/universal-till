package pages

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
)

// Reader bug 2026-12-13: nothing in production code created the built-in
// tap_to_pay row, so after the join the DevKit offered no card tile (ADR-0235
// Decision 2 assumes the row exists).
func TestEnsureBuiltInReader_CreatesTheRowOnTheReaderChannelOnly(t *testing.T) {
	e := tapSettingsRig(t)
	repo := data.NewCardReaderRepo(e.dp.Db)
	ctx := context.Background()
	rows := func() []data.CardReader {
		r, err := repo.ListActive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	ensureBuiltInReader(ctx, e.dp)
	if len(rows()) != 0 {
		t.Fatal("a non-reader build created a built-in reader row")
	}

	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	ensureBuiltInReader(ctx, e.dp)
	ensureBuiltInReader(ctx, e.dp) // idempotent
	got := rows()
	if len(got) != 1 {
		t.Fatalf("want exactly 1 built-in row, got %d: %+v", len(got), got)
	}
	r := got[0]
	if r.Kind != data.CardReaderKindTapToPay || r.Transport != data.CardReaderTransportDeviceOwn ||
		r.MethodKey != "stripe_tap" || r.PluginID != e.plugin || r.Name != "Card reader" {
		t.Fatalf("unexpected row %+v", r)
	}
}

// A join copies the main till's rows (an `iPhone` phone reader, a cloud
// reader). On the reader they are never offered; the built-in row is.
func TestReaderChannel_ForeignRowsIgnoredBuiltInOffered(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e := readerIndexRig(t)
	e.bridge.setCaps(capsReady)
	cardreaders.TapToPayAvailable = func() bool { return true }
	t.Cleanup(func() { cardreaders.TapToPayAvailable = func() bool { return false } })
	cardreaders.SharedCache().Reset()
	for _, q := range []string{
		`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('hr-tap', 'com.universaltill.payment-stripe', 'payment.stripe_tap.readers', 'h', 1)`,
		`INSERT INTO payment_methods (id, name, type, is_active, sort_order, plugin_id) VALUES ('stripe_tap', 'Pay stripe_tap', 'card', 1, 9, 'com.universaltill.payment-stripe')`,
	} {
		if _, err := e.dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := data.NewCardReaderRepo(e.dp.Db).Create(context.Background(), data.CardReader{Name: "iPhone", MethodKey: "stripe_tap", PluginID: e.plugin, ReaderRef: "rd_main", Kind: data.CardReaderKindPhone, Source: data.CardReaderSourcePaired}); err != nil {
		t.Fatal(err)
	}
	page := e.home(t, "cashier")
	if strings.Contains(page, "iPhone") {
		t.Error("the main till's phone reader is shown on the reader")
	}
	if !strings.Contains(page, ">Card reader<") && !strings.Contains(page, "Card reader") {
		t.Error("no Card reader tile on the reader channel")
	}
}

func TestDescribePermission_LockedOnlyOnTheReaderChannel(t *testing.T) {
	if describePermission("device:tap_to_pay").Locked {
		t.Fatal("locked off the reader channel")
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	if !describePermission("device:tap_to_pay").Locked || describePermission("pos.read").Locked {
		t.Fatal("only the card permissions lock on the reader")
	}
}
