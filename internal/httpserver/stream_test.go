package httpserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// An open stream ends when the server shuts down; an ordinary request that is
// still working is allowed to finish.
func TestShutdown_EndsStreamsAndFinishesRequests(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := StreamContext(r)
		defer cancel()
		entered <- struct{}{}
		<-ctx.Done()
	})
	mux.HandleFunc("/work", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
			_, _ = io.WriteString(w, "done")
		case <-r.Context().Done():
		}
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(mux)
	go func() { _ = srv.Serve(ln) }()
	get := func(path string) <-chan string {
		out := make(chan string, 1)
		go func() {
			resp, err := http.Get("http://" + ln.Addr().String() + path)
			if err != nil {
				out <- err.Error()
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			out <- string(b)
		}()
		return out
	}
	stream, work := get("/stream"), get("/work")
	<-entered
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	down := make(chan error, 1)
	go func() { down <- srv.Shutdown(ctx) }()
	if got := <-stream; got != "" {
		t.Fatalf("stream = %q, want a clean end", got)
	}
	close(release)
	if got := <-work; got != "done" {
		t.Fatalf("work = %q, want done", got)
	}
	if err := <-down; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}
