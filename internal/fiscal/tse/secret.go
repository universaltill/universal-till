package tse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Secret holds a PIN or PUK. It never formats, logs, marshals or stringifies
// its value in any verb (ADR-0229 Decision 4 rule 4): %v, %+v, %#v, %s,
// slog, JSON and text marshalling all yield "[REDACTED]". The bytes are
// reachable only through Reveal, which the driver calls at the wire boundary
// and nowhere else. Call Zero when finished.
//
// The bytes sit behind a pointer to an unexported box. fmt cannot call
// methods through an unexported struct field, so a Secret held in a
// lower-case field of another struct (TimeSync.opt) would print its raw
// []byte under %v; behind a pointer it prints an address, never the bytes.
// Copies of a Secret share the box, so Zero wipes every copy.
type Secret struct {
	p *secretBox
}

type secretBox struct{ b []byte }

// Format keeps even a direct print of the box redacted.
func (*secretBox) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

const redacted = "[REDACTED]"

// NewSecret copies b.
func NewSecret(b []byte) Secret { return Secret{p: &secretBox{b: append([]byte(nil), b...)}} }

// SecretFromString copies s.
func SecretFromString(s string) Secret { return NewSecret([]byte(s)) }

// Len is the secret's length (not itself secret for fixed-length PINs).
func (s Secret) Len() int {
	if s.p == nil {
		return 0
	}
	return len(s.p.b)
}

// IsZero reports an empty secret.
func (s Secret) IsZero() bool { return s.Len() == 0 }

// Reveal returns the bytes. Only the wire encoder may call this.
func (s Secret) Reveal() []byte {
	if s.p == nil {
		return nil
	}
	return s.p.b
}

// Zero overwrites the bytes.
func (s *Secret) Zero() {
	if s.p == nil {
		return
	}
	for i := range s.p.b {
		s.p.b[i] = 0
	}
	s.p.b = nil
}

func (Secret) String() string                 { return redacted }
func (Secret) GoString() string               { return redacted }
func (Secret) Format(f fmt.State, _ rune)     { _, _ = f.Write([]byte(redacted)) }
func (Secret) LogValue() slog.Value           { return slog.StringValue(redacted) }
func (Secret) MarshalText() ([]byte, error)   { return []byte(redacted), nil }
func (Secret) MarshalJSON() ([]byte, error)   { return []byte(`"` + redacted + `"`), nil }
func (Secret) MarshalBinary() ([]byte, error) { return []byte(redacted), nil }

// CheckRedaction formats a canary Secret (and a TimeSync that holds one)
// through every path a log line, an audit payload or an error could take, and
// fails when any of it shows the canary bytes. The signing device service runs
// it before it starts, so a later change that breaks the redaction contract
// above (ADR-0229 Decision 4 rule 4) leaves the card unused instead of
// printing a PIN. It touches no card.
func CheckRedaction() error {
	const canary = "7f3a9c1e"
	s := SecretFromString(canary)
	ts := NewTimeSync(nil, TimeSyncOptions{TimeAdminPIN: s})
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("check", "secret", s)
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("check", "secret", s)
	js, err := json.Marshal(struct{ S Secret }{s})
	if err != nil {
		return err
	}
	txt, err := s.MarshalText()
	if err != nil {
		return err
	}
	bin, err := s.MarshalBinary()
	if err != nil {
		return err
	}
	out := []string{
		fmt.Sprintf("%v|%+v|%#v|%s|%q|%x|%d", s, s, s, s, s, s, s),
		fmt.Sprintf("%v|%+v|%#v|%s", s.p, s.p, s.p, ts),
		fmt.Sprintf("%v|%+v|%#v", ts, &ts, ts),
		s.String(), s.GoString(), ts.String(), ts.GoString(),
		logged.String(), string(js), string(txt), string(bin),
	}
	hexed := fmt.Sprintf("%x", []byte(canary))
	for _, o := range out {
		if strings.Contains(o, canary) || strings.Contains(o, hexed) {
			return errors.New("tse: a Secret prints its value; refusing to use the signing device")
		}
	}
	return nil
}
