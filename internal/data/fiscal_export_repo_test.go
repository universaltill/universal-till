package data_test

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8977: which day closings still need their export files.
func TestFiscalExports(t *testing.T) {
	d := dayDB(t)
	ctx := context.Background()
	keep := func(ref, kind, env, queue, at string) {
		t.Helper()
		if err := data.NewPOSRepo(d).KeepFiscalOtherReceipt(ctx, data.FiscalOtherReceipt{Ref: ref, Kind: kind, Provider: "prov", Environment: env, ReceiptNo: "ft#" + ref, QueueID: queue, SignedAt: at, Signatures: "[]"}); err != nil {
			t.Fatal(err)
		}
	}
	keep("old-queue", "day_close", "production", "q-0", "2026-01-01T20:00:00Z")
	keep("day-2", "day_close", "production", "q-1", "2026-01-16T20:00:00.5Z")
	keep("day-1", "day_close", "production", "q-1", "2026-01-15T20:00:00Z")
	keep("cash", "cash_movement", "production", "q-1", "2026-01-16T12:00:00Z")
	keep("test", "day_close", "sandbox", "q-1", "2026-01-16T21:00:00Z")
	r := data.NewFiscalExportRepo(d)
	got, err := r.DayClosings(ctx, "prov", "production")
	if err != nil || len(got) != 2 || got[0].Ref != "day-1" || got[1].Ref != "day-2" {
		t.Fatalf("closings = %+v, %v", got, err)
	}
	if !got[0].Previous.IsZero() || !got[1].Previous.Equal(got[0].At) || got[1].No != "ft#day-2" || got[0].Closing || got[0].Device {
		t.Fatalf("closings = %+v", got)
	}
	if s, err := r.DeviceLog(ctx, "prov", "production", "q-1"); err != nil || s.Newest != 0 || !s.LastWhole.IsZero() {
		t.Fatalf("log state = %+v, %v", s, err)
	}
	at := time.Date(2026, 1, 16, 21, 0, 0, 0, time.UTC)
	for _, err := range []error{
		r.RecordClosing(ctx, "prov", "production", got[0], at), r.RecordClosing(ctx, "prov", "production", got[0], at), // twice is fine
		r.RecordDevice(ctx, "prov", "production", got[0], true, 500, at),
		r.RecordDevice(ctx, "prov", "production", got[1], false, 900, at.Add(time.Hour)),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err = r.DayClosings(ctx, "prov", "production")
	if err != nil || !got[0].Closing || !got[0].Device || got[1].Closing || !got[1].Device {
		t.Fatalf("after storing: %+v, %v", got, err)
	}
	if s, err := r.DeviceLog(ctx, "prov", "production", "q-1"); err != nil || s.Newest != 900 || !s.LastWhole.Equal(at) {
		t.Fatalf("log state = %+v, %v", s, err)
	}
	// A new account is a new device: nothing of it is stored yet.
	if s, err := r.DeviceLog(ctx, "prov", "production", "q-2"); err != nil || s.Newest != 0 {
		t.Fatalf("other queue = %+v, %v", s, err)
	}
}
