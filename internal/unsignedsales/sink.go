package unsignedsales

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/netaccess"
)

// Batch is one send unit. ID is the idempotency key: a retry carries the same
// ID and the same sales.
type Batch struct {
	ID      string
	Payload Payload
}

// UnsignedSalesSink delivers one batch. It returns nil only when the
// destination accepted the batch (a 2xx answer for the HTTP sink).
type UnsignedSalesSink interface {
	Send(ctx context.Context, b Batch) error
}

// SendError carries a short code only: never a payload, a URL or a secret.
type SendError struct{ Code string }

func (e *SendError) Error() string { return "unsigned sales send failed: " + e.Code }

// Code extracts the short code of a send error ("send_failed" when unknown).
func Code(err error) string {
	var se *SendError
	if errors.As(err, &se) {
		return se.Code
	}
	return "send_failed"
}

// SendTimeout bounds one HTTP send.
const SendTimeout = 10 * time.Second

// ErrBlockedDestination is returned for a destination that is not allowed.
var ErrBlockedDestination = &SendError{Code: "blocked_destination"}

// ValidateDestination checks a destination URL and returns its host for the
// manager to see. HTTPS only; no credentials in the URL; no loopback,
// link-local or private host unless allowPrivate (a dev build).
func ValidateDestination(raw string, allowPrivate bool) (host string, err error) {
	raw = strings.TrimSpace(raw)
	u, perr := url.Parse(raw)
	if perr != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", ErrBlockedDestination
	}
	h := strings.ToLower(u.Hostname())
	if !allowPrivate {
		if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
			return "", ErrBlockedDestination
		}
		if ip, e := netip.ParseAddr(h); e == nil && BlockedIP(ip) {
			return "", ErrBlockedDestination
		}
	}
	return u.Host, nil
}

// BlockedIP reports whether an address is loopback, link-local, private,
// unspecified, multicast or otherwise not a public destination.
func BlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		(ip.Is4() && ip.As4()[0] == 100 && ip.As4()[1]&0xc0 == 64) // 100.64.0.0/10 carrier-grade NAT
}

// HTTPSink is the stub sink: it POSTs the batch's JSON to the destination. It
// is not an agreed interface with any authority or reseller.
type HTTPSink struct {
	url    string
	client *http.Client
}

// NewHTTPSink validates the destination and builds a sink with a verified-TLS
// client, a 10 second timeout, no redirects, and a dialer that refuses a
// non-public address at connect time (so a hostname that resolves to a private
// address is refused too) unless allowPrivate.
func NewHTTPSink(dest string, allowPrivate bool) (*HTTPSink, error) {
	if _, err := ValidateDestination(dest, allowPrivate); err != nil {
		return nil, err
	}
	dial := netaccess.DialContext(SendTimeout, 0)
	if !allowPrivate {
		// Resolve first, refuse any non-public answer, then dial the vetted
		// address itself: a name that resolves to a private address never
		// gets a connection, and the resolver cannot be raced after the check.
		inner := dial
		dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, ErrBlockedDestination
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, err
			}
			for _, ip := range ips {
				if BlockedIP(ip) {
					return nil, ErrBlockedDestination
				}
			}
			return inner(ctx, network, net.JoinHostPort(ips[0].String(), port))
		}
	}
	tr := &http.Transport{
		DialContext:         dial,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: SendTimeout,
		Proxy:               nil,
		DisableKeepAlives:   true,
	}
	client := netaccess.NewClientWithTransport(SendTimeout, tr)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &HTTPSink{
		url:    strings.TrimSpace(dest),
		client: client,
	}, nil
}

// Send posts the batch; only a 2xx answer is success.
func (s *HTTPSink) Send(ctx context.Context, b Batch) error {
	body, err := MarshalPayload(b.Payload)
	if err != nil {
		return &SendError{Code: "encode"}
	}
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return ErrBlockedDestination
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", b.ID)
	resp, err := s.client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, ErrBlockedDestination):
			return ErrBlockedDestination
		case errors.Is(err, context.DeadlineExceeded):
			return &SendError{Code: "timeout"}
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return &SendError{Code: "timeout"}
		}
		if strings.Contains(err.Error(), "blocked_destination") {
			return ErrBlockedDestination
		}
		if strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:") {
			return &SendError{Code: "tls"}
		}
		return &SendError{Code: "network"}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &SendError{Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}
	return nil
}

// TestSink records batches; Err (if set) is returned instead of success.
type TestSink struct {
	Batches []Batch
	Err     error
	// Block, if set, is waited on (or ctx) before returning, to model a hang.
	Block chan struct{}
}

// Send implements UnsignedSalesSink.
func (t *TestSink) Send(ctx context.Context, b Batch) error {
	if t.Block != nil {
		select {
		case <-t.Block:
		case <-ctx.Done():
			return &SendError{Code: "timeout"}
		}
	}
	if t.Err != nil {
		return t.Err
	}
	t.Batches = append(t.Batches, b)
	return nil
}
