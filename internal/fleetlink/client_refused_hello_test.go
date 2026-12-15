package fleetlink

import (
	"context"
	"testing"
	"time"
)

// ut-docs#8132: a till promoted between the dial and the main till's hello
// refuses that hello (OnHello writes nothing, ut-docs#7248) and its Target is
// gone. The link must drop at once: no report as a replica to the old main
// till, and no link held for a recheck interval.

// runHelloLink runs one link over a fake conn, delivers the main till's
// hello, and returns the conn and the channel runLink's end arrives on.
func runHelloLink(t *testing.T, onHello func(tt *testTarget)) (*fakeConn, <-chan linkEnd) {
	t.Helper()
	cfg := fastConfig()
	tgt := Target{BaseURL: "http://main.invalid", Bearer: "good-till-2"}
	tt := &testTarget{}
	tt.set(tgt)
	opts := fastClientOptions(cfg, tt, &clientRec{}, advertised())
	opts.RecheckEvery = time.Hour // only the hello path may notice the change
	opts.OnHello = func(context.Context, Hello, string) { onHello(tt) }
	c := NewClient(opts)
	conn := newFakeConn()
	ctx, cancel := context.WithCancel(context.Background())
	ends := make(chan linkEnd, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		end, _ := c.runLink(ctx, tgt, conn)
		ends <- end
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("runLink did not return after cancel")
		}
	})
	conn.send(t, mustMsg(t, "m1", TypeHello, "", Hello{TillID: "main", Role: "main", Version: "v1.0.0", SyncProtocol: SyncProtocolLevel}))
	return conn, ends
}

// writtenTypes drains every frame written so far (pings skipped).
func writtenTypes(t *testing.T, conn *fakeConn) []string {
	t.Helper()
	var out []string
	for {
		select {
		case b := <-conn.out:
			e, err := Decode(b)
			if err != nil {
				t.Fatalf("undecodable frame %s: %v", b, err)
			}
			if e.Type != TypePing {
				out = append(out, e.Type)
			}
		default:
			return out
		}
	}
}

func TestClient_RefusedHelloDropsLinkWithoutAReport_8132(t *testing.T) {
	conn, ends := runHelloLink(t, func(tt *testTarget) {
		// The promote cleared sync.primary_url: no main till any more.
		tt.mu.Lock()
		tt.ok = false
		tt.mu.Unlock()
	})
	select {
	case end := <-ends:
		if end != endRetarget {
			t.Fatalf("link ended as %d, want endRetarget (%d)", end, endRetarget)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("link still up after a refused hello")
	}
	for _, typ := range writtenTypes(t, conn) {
		if typ == TypeReport {
			t.Fatal("sent a replica report to the old main till after a refused hello")
		}
	}
	if _, closed := conn.closeCode(); !closed {
		t.Fatal("conn not closed")
	}
}

func TestClient_AcceptedHelloStillReportsAndStaysLinked_8132(t *testing.T) {
	conn, ends := runHelloLink(t, func(*testTarget) {})
	deadline := time.After(2 * time.Second)
	for got := false; !got; {
		select {
		case b := <-conn.out:
			e, err := Decode(b)
			if err != nil {
				t.Fatal(err)
			}
			got = e.Type == TypeReport
		case <-deadline:
			t.Fatal("no report after the main till's hello")
		}
	}
	select {
	case end := <-ends:
		t.Fatalf("a replica's link ended (%d) after its hello", end)
	case <-time.After(100 * time.Millisecond):
	}
}
