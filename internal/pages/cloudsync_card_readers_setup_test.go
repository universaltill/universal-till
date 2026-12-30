package pages

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

const testReaderPlugin = "com.example.payment-demo"

func resetCardReaderSearch(t *testing.T) {
	t.Helper()
	reset := func() {
		cardReaderSearch.Lock()
		cardReaderSearch.last = nil
		cardReaderSearch.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func activeReaders(t *testing.T, d *common.Deps) []data.CardReader {
	t.Helper()
	rows, err := data.NewCardReaderRepo(d.Db).ListActive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func readerReport(t *testing.T, d *common.Deps) (cardReaderSetupReport, string) {
	t.Helper()
	raw, err := json.Marshal(remoteCardReaderSetupReport(t.Context(), d))
	if err != nil {
		t.Fatal(err)
	}
	var r cardReaderSetupReport
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r, string(raw)
}

func wantReason(t *testing.T, err error, key string) {
	t.Helper()
	var re *cloudsync.ReasonError
	if !errors.As(err, &re) || re.Key != key || re.Message == "" || re.Message == key {
		t.Fatalf("err = %v, want the reason %s in words", err, key)
	}
}

func TestCloudCardReader_AddsOnlyWhatTheProviderLists(t *testing.T) {
	_, d := authRig(t)
	rp := seedReaderPlugin(t, d, testReaderPlugin, "demo", true)
	rp.readersAnswer = listAnswer(rdr("tmr_FRONT1", "Front", "online", true))
	add := func(ref string) (string, error) {
		return cloudAddCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"method_key": "demo", "reader_ref": ref})
	}
	_, err := add("tmr_MADEUP")
	wantReason(t, err, "card_reader.settings.err_ref")
	_, err = add("../v1/refunds")
	wantReason(t, err, "card_reader.settings.err_ref")
	for range 2 { // a redelivery adds nothing
		if msg, err := add("tmr_FRONT1"); err != nil || msg != "card reader Front added" {
			t.Fatalf("msg=%q err=%v", msg, err)
		}
	}
	rows := activeReaders(t, d)
	if len(rows) != 1 || rows[0].ReaderRef != "tmr_FRONT1" || rows[0].Mode != data.CardReaderModeLive {
		t.Fatalf("rows = %+v", rows)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='card_reader_added' AND actor_id='system'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audits = %d %v", n, err)
	}
}

func TestCloudCardReader_ExternalChangeAndRemove(t *testing.T) {
	_, d := authRig(t)
	for _, name := range []string{"Bar", "Counter", "Counter"} {
		if _, err := cloudAddCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"external": true, "name": name}); err != nil {
			t.Fatal(err)
		}
	}
	rows := activeReaders(t, d)
	if len(rows) != 2 || rows[1].Name != "Counter" {
		t.Fatalf("rows = %+v", rows)
	}
	id := rows[1].ID
	change := func(p cloudsync.ShopSetupPayload) error {
		p["reader_id"] = id
		_, err := cloudChangeCardReader(t.Context(), d, p)
		return err
	}
	for range 2 { // the place in the list, not a step: a redelivery moves nothing
		if err := change(cloudsync.ShopSetupPayload{"name": "Till 1", "position": float64(0)}); err != nil {
			t.Fatal(err)
		}
	}
	if rows = activeReaders(t, d); rows[0].Name != "Till 1" || rows[1].Name != "Bar" {
		t.Fatalf("rows = %+v", rows)
	}
	wantReason(t, change(cloudsync.ShopSetupPayload{"name": "Bar"}), "card_reader.settings.err_name")
	// A terminal the till cannot reach needs a cashier.
	wantReason(t, change(cloudsync.ShopSetupPayload{"kiosk_default": true}), "card_reader.settings.err_ref")
	if err := change(cloudsync.ShopSetupPayload{}); err == nil {
		t.Fatal("an empty change was applied")
	}
	remove := func(id string) error {
		_, err := cloudRemoveCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"reader_id": id})
		return err
	}
	if !cardreaders.SharedInFlight().Acquire(id) {
		t.Fatal("not acquired")
	}
	wantReason(t, remove(id), "card_reader.settings.err_in_use")
	cardreaders.SharedInFlight().Release(id)
	for range 2 {
		if err := remove(id); err != nil {
			t.Fatal(err)
		}
	}
	if rows = activeReaders(t, d); len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	wantReason(t, remove("nope"), "cardreadersetup.error.gone")
}

func TestCloudFindCardReaders(t *testing.T) {
	_, d := authRig(t)
	d.CloudSyncNow = make(chan struct{}, 1)
	resetCardReaderSearch(t)
	find := func(want string) cardReaderSearchReport {
		t.Helper()
		if _, err := cloudFindCardReaders(t.Context(), d, cloudsync.ShopSetupPayload{}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if r, _ := readerReport(t, d); r.Search != nil && r.Search.State == want {
				return *r.Search
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("never %s", want)
		return cardReaderSearchReport{}
	}
	if s := find("failed"); s.Error != "no_plugin" || s.Found != nil {
		t.Fatalf("no plugin: %+v", s)
	}
	rp := seedReaderPlugin(t, d, testReaderPlugin, "demo", true)
	rp.readersAnswer = listAnswer(rdr("tmr_FRONT1", "Front", "online", false))
	s := find("done")
	if len(s.Found) != 1 || s.Found[0].Ref != "tmr_FRONT1" || s.Found[0].Name != "Front" || s.Found[0].Added {
		t.Fatalf("found = %+v", s.Found)
	}
	if n := len(activeReaders(t, d)); n != 0 {
		t.Fatalf("a search from my. added %d readers", n)
	}
	select {
	case <-d.CloudSyncNow:
	case <-time.After(2 * time.Second):
		t.Fatal("the end of the search did not wake the check-in")
	}
	if _, raw := readerReport(t, d); strings.Contains(raw, "SER123") {
		t.Fatalf("a serial number was reported: %s", raw)
	}
	rp.readersAnswer = func(map[string]any) (json.RawMessage, error) {
		return json.RawMessage(`{"error":"no_secret_key"}`), nil
	}
	if s := find("failed"); s.Error != "no_secret_key" || s.Found != nil {
		t.Fatalf("error answer: %+v", s)
	}
}

func TestCardReaderSetupReport(t *testing.T) {
	_, d := authRig(t)
	resetCardReaderSearch(t)
	if r, _ := readerReport(t, d); r.Readers == nil || len(r.Readers) != 0 || r.Search != nil || r.Max != data.MaxActiveCardReaders {
		t.Fatalf("fresh till: %+v", r)
	}
	seedReaderPlugin(t, d, testReaderPlugin, "demo", true)
	if _, err := cloudAddCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"external": true, "name": "Bar"}); err != nil {
		t.Fatal(err)
	}
	r, _ := readerReport(t, d)
	if len(r.Readers) != 1 || r.Readers[0].Kind != data.CardReaderKindExternal || r.Readers[0].KioskAllowed || len(r.Providers) != 1 || r.Providers[0].Method != "demo" {
		t.Fatalf("report = %+v", r)
	}
}

// The readers are reported only while the cloud asks for them for this shop.
func TestCardReaderSetup_SentOnlyWhenTheCloudAsks(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	resetCardReaderSearch(t)
	for asked, want := range map[string]bool{"": false, "printer_setup": false, "card_reader_setup": true} {
		if err := d.Settings.Set(t.Context(), entitlement.KeySetupReports, asked); err != nil {
			t.Fatal(err)
		}
		extra := map[string]any{}
		(&configReportGate{}).add(t.Context(), d, extra)
		if hasKey(extra, "card_reader_setup") != want {
			t.Errorf("asked for %q: sent = %v, want %v", asked, !want, want)
		}
	}
}

// The audit names the reader and each thing that changed: which reader the
// self-order kiosk uses decides where card payments go.
func TestCloudChangeCardReader_AuditSaysWhatChanged(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	repo := data.NewCardReaderRepo(d.Db)
	c, err := repo.Create(t.Context(), data.CardReader{Name: "Old", MethodKey: data.PaymentMethodCardExternal, Kind: data.CardReaderKindExternal})
	if err != nil {
		t.Fatal(err)
	}
	p := cloudsync.ShopSetupPayload{"device_id": "d", "reader_id": c.ID, "name": "New", "position": float64(0)}
	if _, err := cloudChangeCardReader(t.Context(), d, p); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := d.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='card_reader_changed'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"was":"Old"`, `"name":"New"`, `"position":0`} {
		if !strings.Contains(got, want) {
			t.Errorf("audit %s lacks %s", got, want)
		}
	}
}

// One message is one change: a refused part leaves the others undone too, and
// a repeated message is not written to the log again.
func TestCloudChangeCardReader_AllOrNothing(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	repo := data.NewCardReaderRepo(d.Db)
	c, err := repo.Create(t.Context(), data.CardReader{Name: "Old", MethodKey: data.PaymentMethodCardExternal, Kind: data.CardReaderKindExternal})
	if err != nil {
		t.Fatal(err)
	}
	audits := func() (n int) {
		if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='card_reader_changed'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// An external reader cannot serve the kiosk.
	if _, err := cloudChangeCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"reader_id": c.ID, "name": "New", "kiosk_default": true}); err == nil {
		t.Fatal("the kiosk choice was taken")
	}
	if got, _ := repo.Get(t.Context(), c.ID); got.Name != "Old" || audits() != 0 {
		t.Errorf("after a refusal: name %q, %d audits", got.Name, audits())
	}
	for range 2 {
		if _, err := cloudChangeCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"reader_id": c.ID, "name": "New", "position": float64(0), "kiosk_default": false}); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := repo.Get(t.Context(), c.ID); got.Name != "New" || audits() != 1 {
		t.Errorf("after the same message twice: name %q, %d audits", got.Name, audits())
	}
}

func TestCloudChangeCardReader_MovesToAPlace(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	repo := data.NewCardReaderRepo(d.Db)
	var ids []string
	for _, n := range []string{"A", "B", "C", "D"} {
		c, err := repo.Create(t.Context(), data.CardReader{Name: n, MethodKey: data.PaymentMethodCardExternal, Kind: data.CardReaderKindExternal})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	order := func() (s string) {
		rows, err := repo.ListActive(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			s += r.Name
		}
		return s
	}
	for _, step := range []struct {
		id, want string
		to       float64
	}{{ids[3], "DABC", 0}, {ids[0], "DBCA", 9}, {ids[0], "DBAC", 2}} {
		if _, err := cloudChangeCardReader(t.Context(), d, cloudsync.ShopSetupPayload{"reader_id": step.id, "position": step.to}); err != nil || order() != step.want {
			t.Errorf("to %v: %s %v, want %s", step.to, order(), err, step.want)
		}
	}
}
