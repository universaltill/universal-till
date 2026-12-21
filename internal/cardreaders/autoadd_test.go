package cardreaders

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8204 slice 1: the test-shop auto-add decision.

type fakeStore struct {
	mu      sync.Mutex
	calls   int
	err     error
	active  []data.DiscoveredReader
	removed map[string]bool // method|ref
	cap     int
}

func (f *fakeStore) AddDiscovered(_ context.Context, in data.DiscoveredReader) (data.DiscoveredResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return data.DiscoveredResult{}, f.err
	}
	if f.removed[in.MethodKey+"|"+in.ReaderRef] {
		return data.DiscoveredResult{Outcome: data.DiscoveredAlreadyPresent}, nil
	}
	n := 0
	for _, a := range f.active {
		if a.MethodKey == in.MethodKey && a.ReaderRef == in.ReaderRef {
			return data.DiscoveredResult{Outcome: data.DiscoveredAlreadyPresent}, nil
		}
		if a.MethodKey == in.MethodKey {
			n++
		}
	}
	if in.OnlyIfMethodEmpty && n > 0 {
		return data.DiscoveredResult{Outcome: data.DiscoveredMethodHasReaders}, nil
	}
	if f.cap > 0 && len(f.active) >= f.cap {
		return data.DiscoveredResult{Outcome: data.DiscoveredLimit}, nil
	}
	f.active = append(f.active, in)
	return data.DiscoveredResult{Outcome: data.DiscoveredAdded, Reader: data.CardReader{
		ID: "id1", Name: in.Name, MethodKey: in.MethodKey, ReaderRef: in.ReaderRef, Kind: data.CardReaderKindCloud, Source: data.CardReaderSourceAuto}}, nil
}

func canned(s string) ListQuerier {
	return func(context.Context, string) (json.RawMessage, error) { return json.RawMessage(s), nil }
}

const oneReady = `{"readers":[{"reader_id":"tmr_A","label":"Counter","state":"ready"}]}`

func in(testShop bool) AutoAddInput {
	return AutoAddInput{Method: "m", PluginID: "plug", TestShop: testShop, FallbackName: "Card reader"}
}

func TestAutoAdd_OneOnlineReaderAddsOne(t *testing.T) {
	st := &fakeStore{}
	res := AutoAdd(context.Background(), in(true), canned(oneReady), st)
	if !res.Added || res.Reason != ReasonAdded || res.ID != "id1" || res.Name != "Counter" || res.Kind != data.CardReaderKindCloud || res.Ref != "tmr_A" || len(res.Found) != 1 {
		t.Fatalf("res = %+v", res)
	}
	st = &fakeStore{}
	res = AutoAdd(context.Background(), in(true), canned(`{"readers":[{"reader_id":"tmr_A","label":"\u0001","state":"busy"}]}`), st)
	if !res.Added || res.Name != "Card reader" {
		t.Fatalf("fallback res = %+v", res)
	}
}

func TestAutoAdd_RerunStillOneRow(t *testing.T) {
	st := &fakeStore{}
	AutoAdd(context.Background(), in(true), canned(oneReady), st)
	res := AutoAdd(context.Background(), in(true), canned(oneReady), st)
	if res.Added || res.Reason != ReasonAlreadyPresent && res.Reason != ReasonHasReaders || len(st.active) != 1 {
		t.Fatalf("res = %+v rows=%d", res, len(st.active))
	}
	st = &fakeStore{}
	var wg sync.WaitGroup
	added := 0
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if AutoAdd(context.Background(), in(true), canned(oneReady), st).Added {
				mu.Lock()
				added++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if added != 1 || len(st.active) != 1 {
		t.Fatalf("added=%d rows=%d", added, len(st.active))
	}
}

func TestAutoAdd_LiveShopNever(t *testing.T) {
	st := &fakeStore{}
	res := AutoAdd(context.Background(), in(false), canned(oneReady), st)
	if res.Added || res.Reason != ReasonLiveShop || st.calls != 0 || len(res.Found) != 1 {
		t.Fatalf("res = %+v calls=%d", res, st.calls)
	}
}

func TestAutoAdd_SeveralNoAdd(t *testing.T) {
	st := &fakeStore{}
	res := AutoAdd(context.Background(), in(true), canned(`{"readers":[{"reader_id":"A","state":"ready"},{"reader_id":"B","state":"busy"}]}`), st)
	if res.Added || res.Reason != ReasonSeveral || st.calls != 0 {
		t.Fatalf("res = %+v", res)
	}
	// offline readers are not counted
	res = AutoAdd(context.Background(), in(true), canned(`{"readers":[{"reader_id":"A","state":"ready"},{"reader_id":"B","state":"offline"},{"reader_id":"C","state":"unknown"}]}`), st)
	if !res.Added || res.Ref != "A" || len(res.Found) != 3 {
		t.Fatalf("one online + offline: %+v", res)
	}
}

func TestAutoAdd_NoneNoAdd(t *testing.T) {
	for _, body := range []string{`{"readers":[{"reader_id":"A","state":"offline"},{"reader_id":"B","state":"needs_setup"}]}`, `{}`, `{"readers":[]}`, `{`, ``} {
		st := &fakeStore{}
		res := AutoAdd(context.Background(), in(true), canned(body), st)
		if res.Added || res.Reason != ReasonNone || st.calls != 0 {
			t.Errorf("%q: res = %+v", body, res)
		}
	}
}

func TestAutoAdd_RemovedNotResurrected(t *testing.T) {
	st := &fakeStore{removed: map[string]bool{"m|tmr_A": true}}
	res := AutoAdd(context.Background(), in(true), canned(oneReady), st)
	if res.Added || res.Reason != ReasonAlreadyPresent || len(st.active) != 0 {
		t.Fatalf("res = %+v", res)
	}
}

func TestAutoAdd_QuerierFailure(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	cases := map[string]ListQuerier{
		"error": func(context.Context, string) (json.RawMessage, error) { return nil, errors.New("down") },
		"panic": func(context.Context, string) (json.RawMessage, error) { panic("boom") },
		"hang": func(context.Context, string) (json.RawMessage, error) {
			<-release
			return json.RawMessage(oneReady), nil
		},
	}
	for name, q := range cases {
		st := &fakeStore{}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		start := time.Now()
		res := AutoAdd(ctx, in(true), q, st)
		cancel()
		if res.Added || res.Reason != ReasonUnavailable || st.calls != 0 {
			t.Errorf("%s: res = %+v calls=%d", name, res, st.calls)
		}
		if time.Since(start) > time.Second {
			t.Errorf("%s: took %v", name, time.Since(start))
		}
	}
}

func TestAutoAdd_Limit(t *testing.T) {
	st := &fakeStore{cap: 1, active: []data.DiscoveredReader{{MethodKey: "other", ReaderRef: "x"}}}
	res := AutoAdd(context.Background(), in(true), canned(oneReady), st)
	if res.Added || res.Reason != ReasonLimit {
		t.Fatalf("res = %+v", res)
	}
}

func TestAutoAdd_StoreError(t *testing.T) {
	st := &fakeStore{err: errors.New("disk full")}
	res := AutoAdd(context.Background(), in(true), canned(oneReady), st)
	if res.Added || res.Reason != ReasonStoreFailed {
		t.Fatalf("res = %+v", res)
	}
}

func TestAutoAdd_TruncatedListNeverAutoAdds(t *testing.T) {
	st := &fakeStore{}
	res := AutoAdd(context.Background(), in(true), canned(manyRows(20, 3, 20)), st)
	if res.Added || res.Reason != ReasonSeveral || st.calls != 0 {
		t.Fatalf("res = %+v calls=%d", res, st.calls)
	}
	// a truncated list with no online reader in view is still not "one"
	st = &fakeStore{}
	res = AutoAdd(context.Background(), in(true), canned(manyRows(20, 20)), st)
	if res.Added || st.calls != 0 {
		t.Fatalf("res = %+v calls=%d", res, st.calls)
	}
}

func TestAutoAdd_PanicReturnsPromptly(t *testing.T) {
	st := &fakeStore{}
	start := time.Now()
	res := AutoAdd(context.Background(), in(true), func(context.Context, string) (json.RawMessage, error) { panic("boom") }, st)
	if res.Added || res.Reason != ReasonUnavailable || st.calls != 0 {
		t.Fatalf("res = %+v", res)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("panic took %v, Deadline is %v", d, Deadline)
	}
}

type ctxStore struct{ fakeStore }

func (c *ctxStore) AddDiscovered(ctx context.Context, in data.DiscoveredReader) (data.DiscoveredResult, error) {
	if err := ctx.Err(); err != nil {
		return data.DiscoveredResult{}, err
	}
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) < time.Second {
		return data.DiscoveredResult{}, errors.New("store ctx shares the spent list deadline")
	}
	return c.fakeStore.AddDiscovered(ctx, in)
}

func TestAutoAdd_StoreHasOwnContext(t *testing.T) {
	st := &ctxStore{}
	q := func(ctx context.Context, _ string) (json.RawMessage, error) {
		dl, _ := ctx.Deadline()
		time.Sleep(time.Until(dl) - 100*time.Millisecond) // answers just before its deadline
		return json.RawMessage(oneReady), nil
	}
	res := AutoAdd(context.Background(), in(true), q, st)
	if !res.Added || res.Reason != ReasonAdded {
		t.Fatalf("res = %+v", res)
	}
}

var _ AutoAdder = (*data.CardReaderRepo)(nil)
