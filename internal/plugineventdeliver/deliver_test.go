package plugineventdeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// ADR-0121 section 9 (ut-docs#3162): delivery of one cloud event to one
// installed plugin. Neutral: the plugin and event here are made up.

const (
	pid   = "com.example.one"
	event = "com.example.one.thing.created"
)

type fakePorts struct {
	replica, active, hook, nameOK bool
	firstParty                    bool
	firstPartyErr                 error
	perms                         map[string]bool
	dbErr                         error
	reply                         []byte
	answered                      bool
	askErr                        error

	asked   int
	gotID   string
	gotEv   string
	gotBody string
	audits  []string
}

func ok() *fakePorts {
	return &fakePorts{active: true, hook: true, nameOK: true, firstParty: true,
		perms: map[string]bool{"cloud:directive": true, "events:receive": true},
		reply: []byte(`{"result":"accepted"}`), answered: true}
}

func (f *fakePorts) IsReplica(context.Context) (bool, error) { return f.replica, f.dbErr }
func (f *fakePorts) PluginActive(context.Context, string) (bool, error) {
	return f.active, f.dbErr
}
func (f *fakePorts) EventNameAllowed(string, string) bool { return f.nameOK }
func (f *fakePorts) FirstParty(context.Context, string) (bool, error) {
	return f.firstParty, f.firstPartyErr
}
func (f *fakePorts) PermissionGranted(_ context.Context, _ string, p string) (bool, error) {
	return f.perms[p], f.dbErr
}
func (f *fakePorts) HasHook(context.Context, string, string) (bool, error) { return f.hook, f.dbErr }
func (f *fakePorts) Ask(_ context.Context, id, ev string, payload json.RawMessage) ([]byte, bool, error) {
	f.asked++
	f.gotID, f.gotEv, f.gotBody = id, ev, string(payload)
	return f.reply, f.answered, f.askErr
}
func (f *fakePorts) Audit(_ context.Context, id, ev, result string) {
	f.audits = append(f.audits, id+"|"+ev+"|"+result)
}

func in() Event {
	return Event{DirectiveID: "d-1", PluginID: pid, Event: event, Payload: json.RawMessage(`{"v":1,"first_name":"canary-name"}`)}
}

func TestDeliver_AsksExactlyThatPluginAndReturnsItsAnswer(t *testing.T) {
	p := ok()
	p.reply = []byte("{ \"result\" : \"accepted\" ,\n \"double_booked\": false }\n")
	got, err := Deliver(context.Background(), p, in())
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"result":"accepted","double_booked":false}` {
		t.Fatalf("answer %q, want the plugin's JSON, compact", got)
	}
	if p.asked != 1 || p.gotID != pid || p.gotEv != event || p.gotBody != `{"v":1,"first_name":"canary-name"}` {
		t.Fatalf("asked %d id %q ev %q body %q", p.asked, p.gotID, p.gotEv, p.gotBody)
	}
	if len(p.audits) != 1 || p.audits[0] != pid+"|"+event+"|applied" {
		t.Fatalf("audit %v", p.audits)
	}
}

func TestDeliver_Refusals(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*fakePorts)
		want string
	}{
		{"replica", func(p *fakePorts) { p.replica = true }, CodeMainTillRequired},
		{"plugin not installed or switched off", func(p *fakePorts) { p.active = false }, CodePluginNotInstalled},
		{"event outside the plugin's namespace", func(p *fakePorts) { p.nameOK = false }, CodeEventNotAllowed},
		{"no cloud:directive", func(p *fakePorts) { delete(p.perms, "cloud:directive") }, CodeEventNotAllowed},
		{"no events:receive", func(p *fakePorts) { delete(p.perms, "events:receive") }, CodeEventNotAllowed},
		{"no hook for the event", func(p *fakePorts) { p.hook = false }, CodeEventNotAllowed},
		// Independent review 2026-12-23 B: only a verified first-party
		// release receives a cloud event.
		{"not a first-party release", func(p *fakePorts) { p.firstParty = false }, CodeEventNotAllowed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := ok()
			c.mut(p)
			got, err := Deliver(context.Background(), p, in())
			if err == nil || err.Error() != c.want || got != "" {
				t.Fatalf("got %q err %v, want %s", got, err, c.want)
			}
			if p.asked != 0 {
				t.Fatal("the plugin was asked")
			}
			if len(p.audits) != 1 || p.audits[0] != pid+"|"+event+"|"+c.want {
				t.Fatalf("audit %v", p.audits)
			}
		})
	}
}

func TestDeliver_PluginFailures(t *testing.T) {
	cases := map[string]func(*fakePorts){
		"error or trap":   func(p *fakePorts) { p.askErr = errors.New("trap: canary-secret") },
		"no answer":       func(p *fakePorts) { p.answered = false; p.reply = nil },
		"empty answer":    func(p *fakePorts) { p.reply = []byte("  ") },
		"answer not JSON": func(p *fakePorts) { p.reply = []byte("ok done") },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			p := ok()
			mut(p)
			got, err := Deliver(context.Background(), p, in())
			if err == nil || err.Error() != CodePluginError || got != "" {
				t.Fatalf("got %q err %v, want %s", got, err, CodePluginError)
			}
			if errors.Is(err, ErrRetry) || errors.Is(err, ErrNotReady) {
				t.Fatal("a plugin failure is final for this directive")
			}
		})
	}
}

func TestDeliver_TillStateFailureIsRetryable(t *testing.T) {
	p := ok()
	p.dbErr = errors.New("database is locked")
	_, err := Deliver(context.Background(), p, in())
	if !errors.Is(err, ErrRetry) {
		t.Fatalf("err = %v, want ErrRetry", err)
	}
	if p.asked != 0 {
		t.Fatal("the plugin was asked without the checks")
	}
}

// Independent review 2026-12-23 C: an answer over the limit is never cut
// (a cut makes invalid JSON); it becomes one fixed, short failure message.
func TestDeliver_LongAnswerIsAFixedMarker(t *testing.T) {
	p := ok()
	p.reply = []byte(`{"result":"` + strings.Repeat("é", 400) + `"}`)
	got, err := Deliver(context.Background(), p, in())
	if got != "" || err == nil || err.Error() != "plugin_error: reply too long" {
		t.Fatalf("got %q err %v, want no answer and the reply-too-long marker", got, err)
	}
	if errors.Is(err, ErrRetry) || errors.Is(err, ErrNotReady) {
		t.Fatal("a reply that is too long is final")
	}
	if len(p.audits) != 1 || p.audits[0] != pid+"|"+event+"|"+CodePluginError {
		t.Fatalf("audit %v", p.audits)
	}

	// An answer exactly at the limit passes whole.
	p = ok()
	p.reply = []byte(`{"result":"` + strings.Repeat("a", MaxAnswerBytes-13) + `"}`)
	got, err = Deliver(context.Background(), p, in())
	if err != nil || len(got) != MaxAnswerBytes || !json.Valid([]byte(got)) {
		t.Fatalf("len %d err %v, want the %d-byte answer whole", len(got), err, MaxAnswerBytes)
	}
}

// Independent review 2026-12-23 A: a state of the plugin that passes (the
// call timed out, no free call slot, not on the bus while it reloads,
// switched off for a moment) is ErrNotReady, so the till asks again later
// (bounded in internal/cloudsync). Its text is still the code posted once
// the tries run out.
func TestDeliver_PassingPluginStatesAreNotReady(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*fakePorts)
		code string
	}{
		{"call timed out", func(p *fakePorts) { p.askErr = fmt.Errorf("thing: %w", context.DeadlineExceeded) }, CodePluginError},
		{"call cancelled (the till is stopping)", func(p *fakePorts) { p.askErr = fmt.Errorf("thing: %w", context.Canceled) }, CodePluginError},
		{"port says not ready (no call slot, not on the bus)", func(p *fakePorts) { p.askErr = fmt.Errorf("x: %w", ErrNotReady) }, CodePluginError},
		{"plugin switched off", func(p *fakePorts) { p.active = false }, CodePluginNotInstalled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := ok()
			c.mut(p)
			got, err := Deliver(context.Background(), p, in())
			if got != "" || !errors.Is(err, ErrNotReady) || err.Error() != c.code {
				t.Fatalf("got %q err %v, want ErrNotReady with text %s", got, err, c.code)
			}
			if errors.Is(err, ErrRetry) {
				t.Fatal("not-ready is bounded, not the unbounded till-busy retry")
			}
		})
	}
}

// The payload and the plugin's error text never reach the audit trail.
func TestDeliver_AuditCarriesNoContent(t *testing.T) {
	for _, mut := range []func(*fakePorts){
		func(*fakePorts) {},
		func(p *fakePorts) { p.askErr = errors.New("trap: canary-secret") },
	} {
		p := ok()
		mut(p)
		_, err := Deliver(context.Background(), p, in())
		all := strings.Join(p.audits, " ")
		if err != nil {
			all += " " + err.Error()
		}
		if strings.Contains(all, "canary") {
			t.Fatalf("content leaked: %s", all)
		}
	}
}

// I3: "verified NOT first-party" is final; "could not verify right now" (the
// package unreadable or mid-update) is not ready, retried within the cloud's
// time bound, never delivered meanwhile.
func TestDeliver_FirstPartyUnverifiableIsNotReady(t *testing.T) {
	p := ok()
	p.firstParty, p.firstPartyErr = false, errors.New("package unreadable")
	_, err := Deliver(context.Background(), p, Event{PluginID: pid, Event: event, Payload: []byte(`{}`)})
	var nr *NotReadyError
	if !errors.As(err, &nr) || nr.Code != CodePluginError {
		t.Fatalf("err %v, want not ready (%s)", err, CodePluginError)
	}
	if p.asked != 0 {
		t.Fatal("the plugin was asked without a verified first-party release")
	}
	p = ok()
	p.firstParty = false
	_, err = Deliver(context.Background(), p, Event{PluginID: pid, Event: event, Payload: []byte(`{}`)})
	if errors.As(err, &nr) || err == nil || err.Error() != CodeEventNotAllowed {
		t.Fatalf("err %v, want the final %s", err, CodeEventNotAllowed)
	}
}
