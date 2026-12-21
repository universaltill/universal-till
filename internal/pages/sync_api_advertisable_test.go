package pages

import (
	"net"
	"strings"
)

// advertisableHost is the port-less ancestor of advertisableHostPort, kept as a
// test oracle for the loopback rewrite rules.
func advertisableHost(host string) (string, error) {
	hostOnly, port, err := net.SplitHostPort(host)
	if err != nil {
		hostOnly, port = host, ""
	}
	if ip := net.ParseIP(hostOnly); ip == nil || !ip.IsLoopback() {
		if !strings.EqualFold(hostOnly, "localhost") {
			return host, nil // already something a peer can dial
		}
	}
	lan, err := lanIPv4()
	if err != nil {
		return "", err
	}
	if port == "" {
		return lan, nil
	}
	return net.JoinHostPort(lan, port), nil
}
