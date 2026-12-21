package langstats

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const sample = `[{"code":"de","name":"German","translated_percent":100.0,"total":10},{"code":"ar","name":"Arabic","translated_percent":58.9},{"code":"en_GB","name":"English (United Kingdom)","translated_percent":97.5},{"code":"","name":"x","translated_percent":5},{"code":"bad code","name":"y","translated_percent":5},{"code":"zz","name":"Over","translated_percent":150}]`

func TestParse_KeepsGoodRowsSortedByCodeAndDropsBadOnes(t *testing.T) {
	got, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	want := []Lang{{"ar", "Arabic", 58.9}, {"de", "German", 100}, {"en_GB", "English (United Kingdom)", 97.5}}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if _, err := Parse([]byte(`[]`)); err == nil {
		t.Error("an empty list is an error")
	}
	if _, err := Parse([]byte(`not json`)); err == nil {
		t.Error("garbage is an error")
	}
}

func TestFetch_OneAnonymousGetAndErrorsCarryNoURL(t *testing.T) {
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header
		_, _ = w.Write([]byte(sample))
	}))
	defer srv.Close()
	got, err := Fetch(context.Background(), srv.Client(), srv.URL)
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v err %v", got, err)
	}
	if hdr.Get("Authorization") != "" || hdr.Get("Cookie") != "" {
		t.Error("the request must be anonymous")
	}
	srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL); err == nil || len(err.Error()) > 40 {
		t.Errorf("err = %v, want a short error without the URL", err)
	}
}

func TestCache_ServesStaleAndRefreshesInTheBackgroundOnce(t *testing.T) {
	calls := 0
	done := make(chan struct{}, 4)
	c := &Cache{Fetch: func(context.Context) ([]Lang, error) {
		calls++
		done <- struct{}{}
		return []Lang{{"de", "German", 100}}, nil
	}}
	now := time.Now()
	if got := c.Get(now, nil); got != nil {
		t.Fatalf("a cold cache returns nothing yet, got %+v", got)
	}
	<-done
	time.Sleep(20 * time.Millisecond)
	if got := c.Get(now.Add(time.Minute), nil); len(got) != 1 || got[0].Code != "de" || calls != 1 {
		t.Fatalf("warm cache = %+v calls=%d, want the one answer and no second fetch", got, calls)
	}
}
