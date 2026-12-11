package netreach

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"

	"github.com/universaltill/universal-till/internal/netaccess"
)

// Closed set of failure reason codes. They are safe to show and to put in a
// bug report: never a URL, host, IP or error text.
const (
	ReasonDNS     = "dns"
	ReasonTimeout = "timeout"
	ReasonRefused = "refused"
	ReasonNoRoute = "no_route"
	ReasonTLS     = "tls"
	ReasonProxy   = "proxy"
	// ReasonBlocked: netaccess refused the request (the demo till).
	ReasonBlocked = "blocked"
	ReasonOther   = "other"
)

// classifyReason maps a probe transport error to one reason code.
func classifyReason(err error) string {
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op == "proxyconnect" {
		return ReasonProxy
	}
	var dnsErr *net.DNSError
	var uaErr x509.UnknownAuthorityError
	var hnErr x509.HostnameError
	var ciErr x509.CertificateInvalidError
	var cvErr *tls.CertificateVerificationError
	var rhErr tls.RecordHeaderError
	switch {
	case errors.Is(err, netaccess.ErrDemoDenied):
		return ReasonBlocked
	case errors.As(err, &dnsErr):
		return ReasonDNS
	case errors.As(err, &uaErr), errors.As(err, &hnErr), errors.As(err, &ciErr),
		errors.As(err, &cvErr), errors.As(err, &rhErr):
		return ReasonTLS
	case errors.Is(err, syscall.ECONNREFUSED):
		return ReasonRefused
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return ReasonNoRoute
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return ReasonTimeout
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return ReasonTimeout
	}
	// Alerts and handshake failures arrive as plain text errors.
	if msg := err.Error(); strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:") {
		return ReasonTLS
	}
	return ReasonOther
}
