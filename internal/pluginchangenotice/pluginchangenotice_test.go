package pluginchangenotice

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeStore struct{ m map[string]string }

func (f *fakeStore) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := f.m[k]
	return v, ok, nil
}
func (f *fakeStore) Set(_ context.Context, k, v string) error { f.m[k] = v; return nil }

func newSvc() (*Service, *fakeStore) {
	st := &fakeStore{m: map[string]string{}}
	tick := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return &Service{Store: st, Now: func() time.Time { tick = tick.Add(time.Minute); return tick }}, st
}

func TestAddListsNewestFirstAndKeepsOnlyPluginKeyOriginAt(t *testing.T) {
	s, st := newSvc()
	ctx := context.Background()
	if err := s.Add(ctx, "com.example.pay", []string{"merchant_code"}, OriginCloud); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(ctx, "com.example.pay", []string{"account_id"}, OriginTill); err != nil {
		t.Fatal(err)
	}
	got, err := s.Current(ctx, "")
	if err != nil || len(got) != 2 {
		t.Fatalf("want 2 notices, got %v err %v", got, err)
	}
	if got[0].Key != "account_id" || got[0].Origin != OriginTill || got[1].Key != "merchant_code" || got[1].Origin != OriginCloud {
		t.Fatalf("newest first expected, got %+v", got)
	}
	if got[0].At != "2026-12-01T10:02:00Z" {
		t.Fatalf("At must be the RFC3339 UTC time of the change, got %q", got[0].At)
	}
	for _, f := range []string{"value", "secret", "ver"} {
		if strings.Contains(st.m[SettingKey], `"`+f+`"`) {
			t.Fatalf("the stored list must carry no %q field: %s", f, st.m[SettingKey])
		}
	}
}

func TestSameKeyIsOneLineWithTheNewestOrigin(t *testing.T) {
	s, _ := newSvc()
	ctx := context.Background()
	_ = s.Add(ctx, "p", []string{"k"}, OriginCloud)
	_ = s.Add(ctx, "p", []string{"k"}, OriginTill)
	got, _ := s.Current(ctx, "p")
	if len(got) != 1 || got[0].Origin != OriginTill {
		t.Fatalf("want one till notice, got %+v", got)
	}
}

func TestCapDropsOldest(t *testing.T) {
	s, _ := newSvc()
	ctx := context.Background()
	for i := 0; i < MaxItems+5; i++ {
		_ = s.Add(ctx, "p", []string{fmt.Sprintf("k%02d", i)}, OriginCloud)
	}
	got, _ := s.Current(ctx, "")
	if len(got) != MaxItems {
		t.Fatalf("want %d, got %d", MaxItems, len(got))
	}
	if got[0].Key != "k24" || got[len(got)-1].Key != "k05" {
		t.Fatalf("oldest five must be dropped, got first %s last %s", got[0].Key, got[len(got)-1].Key)
	}
}

func TestDismissOnePluginOrAll(t *testing.T) {
	s, _ := newSvc()
	ctx := context.Background()
	_ = s.Add(ctx, "a", []string{"k"}, OriginCloud)
	_ = s.Add(ctx, "b", []string{"k"}, OriginCloud)
	if err := s.Dismiss(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Current(ctx, "")
	if len(got) != 1 || got[0].PluginID != "b" {
		t.Fatalf("only b must remain, got %+v", got)
	}
	_ = s.Dismiss(ctx, "")
	if got, _ := s.Current(ctx, ""); len(got) != 0 {
		t.Fatalf("all dismissed, got %+v", got)
	}
}

func TestAddIgnoresEmptyAndUnreadableListIsEmpty(t *testing.T) {
	s, st := newSvc()
	ctx := context.Background()
	_ = s.Add(ctx, "", []string{"k"}, OriginCloud)
	_ = s.Add(ctx, "p", nil, OriginCloud)
	if _, ok := st.m[SettingKey]; ok {
		t.Fatal("nothing must be written for an empty add")
	}
	st.m[SettingKey] = "not json"
	if got, err := s.Current(ctx, ""); err != nil || len(got) != 0 {
		t.Fatalf("unreadable list shows nothing, got %v %v", got, err)
	}
}
