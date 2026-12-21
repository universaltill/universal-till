package pages

import (
	"context"
	"os"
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

func TestTillRoleFromForm_ReaderJoinsAsAdditionalOnly(t *testing.T) {
	if r, ok := tillRoleFromForm("satellite"); !ok || r != "satellite" {
		t.Fatalf("satellite must stay valid off the reader, got %q %v", r, ok)
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	if _, ok := tillRoleFromForm("satellite"); ok {
		t.Error("the reader accepted a satellite join")
	}
	if r, ok := tillRoleFromForm(""); !ok || r != "additional" {
		t.Errorf("blank must stay additional, got %q %v", r, ok)
	}
	if _, ok := tillRoleFromForm("additional"); !ok {
		t.Error("additional refused on the reader")
	}
}

// ADR-0235 5a: the on-reader app joins as an additional till only (no
// satellite or main choice); LAN discovery stays (owner 2026-12-13).
func TestJoinForms_ReaderOffersAdditionalWithDiscovery(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)
	normal := getTillsPage(t, mux)
	if !strings.Contains(normal, `value="satellite"`) || !strings.Contains(normal, `id="discover-btn"`) {
		t.Fatal("off the reader the Tills join form must still offer satellite and discovery")
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	body := getTillsPage(t, mux)
	for _, bad := range []string{`value="satellite"`} {
		if strings.Contains(body, bad) {
			t.Errorf("reader Tills join form still offers %q", bad)
		}
	}
	for _, want := range []string{`id="discover-btn"`, `tills-panel-discover`, `tills-tab-discover`} {
		if !strings.Contains(body, want) {
			t.Errorf("reader Tills join form lost %q", want)
		}
	}
	if !strings.Contains(body, `value="additional"`) || !strings.Contains(body, `tills-panel-code`) {
		t.Error("reader join form lost the additional/code path")
	}
}

func TestSetupJoinForm_ReaderOffersAdditionalWithDiscovery(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	mux, _, d := newFullAuthDeps(t)
	registerSyncAPI(mux, d)
	rec := getSetup(mux, "?lang=en", "")
	body := rec.Body.String()
	for _, bad := range []string{`value="satellite"`, `value="main"`} {
		if strings.Contains(body, bad) {
			t.Errorf("reader setup join form still offers %q", bad)
		}
	}
	for _, want := range []string{`id="setup-discover-btn"`, `id="setup-panel-discover"`, `id="setup-tab-discover"`} {
		if !strings.Contains(body, want) {
			t.Errorf("reader setup join form lost %q", want)
		}
	}
	// The setup page is not the base layout: without this body class qr-scan.js's
	// on-reader guard never fires and the WebView's native BarcodeDetector crashes the app.
	if !strings.Contains(body, "on-reader") {
		t.Error("reader setup page body lacks the on-reader class")
	}
	if !strings.Contains(body, `id="setup-panel-code"`) {
		t.Error("reader setup lost the code join")
	}
}

// Owner 2026-12-13 (Stripe S710): the pay screen's reader row said "Tap to Pay on
// iPhone", "Needs internet", "Unknown" and "Could not check this reader" for the
// device's own reader. On the reader it is a built-in reader that reads Ready.
func TestReaderPicker_BuiltInRowIsReadyWithShortLabels(t *testing.T) {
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
	ensureBuiltInReader(context.Background(), e.dp)
	v, err := buildReaderPicker(context.Background(), e.dp, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Rows) != 1 {
		t.Fatalf("want the one built-in row, got %+v", v.Rows)
	}
	r := v.Rows[0]
	if !r.BuiltIn || r.State != "ready" || r.Reason != "" || r.OfflineKey != "" || !r.Selectable {
		t.Fatalf("built-in row must be ready, selectable, no reason, no offline note: %+v", r)
	}
	tpl, err := os.ReadFile("web/ui/partials/card_reader_picker.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tpl), `card_reader.kind.builtin`) {
		t.Error("picker template lost the built-in label")
	}
}
