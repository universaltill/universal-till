// Package lanip answers the one question the till asks from several places:
// "what address can another device on this shop's LAN dial me on?"
//
// It exists because interface enumeration — the obvious answer, and the only
// one this codebase used to have — silently returns NOTHING on Android.
// Android 11+ denies an app the netlink/proc access Go's net.Interfaces()
// needs, so net.InterfaceAddrs() comes back empty on a device that plainly
// does have a Wi-Fi address. Two independent call sites hit that and each
// degraded in its own confusing way (ut-docs#1499, proved on real hardware):
//
//   - discovery.Advertiser fell back to advertising 127.0.0.1 over mDNS, so
//     every peer that found the till dialled its OWN loopback and reported
//     "cannot reach that primary";
//   - pages.advertisableHost failed outright, so "show pairing code" answered
//     409 and htmx — which does not swap non-2xx — rendered nothing at all.
//
// The fallback here is a UDP "dial" that sends no packet: connecting a UDP
// socket only asks the kernel to pick a route and bind a source address,
// which is exactly the address a peer would see, and it needs none of the
// enumeration permissions Android withholds.
package lanip

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

// netInterfaces and probeDial are seams so tests can drive the
// enumeration-denied path (an Android device) on a normal machine, which is
// what made this bug untestable before — see sync_api_test.go's note about
// the coverage gap this closes.
var (
	netInterfaces = net.Interfaces
	ifaceAddrs    = func(i net.Interface) ([]net.Addr, error) { return i.Addrs() }
	probeDial     = net.Dial // netaccess:allow UDP connect for a route lookup only — nothing is ever sent (see probeTargets)
)

// probeTargets are dialled in order when enumeration yields nothing. The mDNS
// multicast group comes first deliberately: it is link-local, so it needs no
// gateway, no DNS and no internet — the isolated shop LAN this product must
// pair two tills on (ADR-0003, offline-first) — and it is the very address
// discovery already multicasts to, so a host that can advertise at all can
// route to it. The public address is only a second chance for a host whose
// multicast route is missing; nothing is ever sent to either.
var probeTargets = []string{"224.0.0.251:5353", "8.8.8.8:80"}

// usable reports whether ip is an address another device on the LAN could
// actually dial: IPv4, not loopback, not a link-local autoconfiguration
// address, not the unspecified address.
func usable(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return false
	}
	return ip.To4() != nil
}

// IPv4s returns every LAN IPv4 this host can be reached on, best first:
// the address of the default route's interface, then other private
// (RFC 1918) addresses of real interfaces, then the rest, and only last the
// addresses of virtual interfaces (VM/Docker bridges, tunnels). The route
// probe is the fallback when enumeration yields nothing. It returns nil —
// never a loopback placeholder — when no such address exists: a caller that
// advertises 127.0.0.1 to the LAN is strictly worse off than one that
// advertises nothing, because it produces a candidate that looks joinable
// and fails on the other device.
func IPv4s() []net.IP {
	if cs := rank(enumerate()); len(cs) > 0 {
		out := make([]net.IP, len(cs))
		for i, c := range cs {
			out[i] = c.ip
		}
		return out
	}
	if ip := probe(); ip != nil {
		return []net.IP{ip}
	}
	return nil
}

// Candidates returns up to max addresses the owner may hand to another
// device, best first, with virtual-interface addresses left out whenever a
// real one exists (a till with only a VM bridge still gets that one, so an
// isolated lab network keeps working).
func Candidates(max int) []net.IP {
	all := rank(enumerate())
	var real []net.IP
	for _, c := range all {
		if !c.virtual {
			real = append(real, c.ip)
		}
	}
	if len(real) == 0 {
		for _, c := range all {
			real = append(real, c.ip)
		}
	}
	if len(real) == 0 {
		if ip := probe(); ip != nil {
			real = []net.IP{ip}
		}
	}
	if max > 0 && len(real) > max {
		real = real[:max]
	}
	return real
}

// IPv4 returns a single LAN IPv4 for callers that can only carry one (a
// pairing code's URL, for instance). The error text is operator-facing.
func IPv4() (string, error) {
	ips := Candidates(1)
	if len(ips) == 0 {
		return "", fmt.Errorf("this till has no network address other than loopback — " +
			"connect it to the shop network before pairing another till")
	}
	return ips[0].To4().String(), nil
}

type cand struct {
	ip      net.IP
	name    string
	virtual bool
}

// virtualIface reports whether an interface name is a bridge, tunnel, VM or
// container network rather than the shop LAN: bridge100 (macOS internet
// sharing/VMs), utun, tun, tap, docker0, br-…, veth…, vmnet…, virbr, vboxnet,
// awdl/llw (Apple direct links), Hyper-V's vEthernet, VPN and overlay names.
func virtualIface(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"bridge", "utun", "tun", "tap", "docker", "br-", "veth", "vmnet", "virbr", "vboxnet",
		"awdl", "llw", "gif", "stf", "ap", "anpi", "ppp", "wg", "zt", "tailscale", "vethernet", "vmware", "virtualbox", "podman", "cni", "flannel", "lxc"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return strings.Contains(n, "vethernet") || strings.Contains(n, "vmware") || strings.Contains(n, "virtualbox")
}

// IsVirtual reports whether ip is an address of a virtual interface of this
// host (a VM/Docker bridge or tunnel), which no other device on the shop LAN
// can reach.
func IsVirtual(ip net.IP) bool {
	for _, c := range enumerate() {
		if c.ip.Equal(ip) {
			return c.virtual
		}
	}
	return false
}

// rank orders candidates best first and marks the virtual ones. The default
// route's source address leads (one kernel route lookup, nothing is sent);
// then private real addresses, other real ones, and virtual ones last.
func rank(in []cand) []cand {
	if len(in) == 0 {
		return nil
	}
	def := defaultRouteIP()
	score := func(c cand) int {
		sc := 0
		switch {
		case c.virtual:
			sc = 30
		case isPrivate(c.ip):
			sc = 10
		default:
			sc = 20
		}
		if def != nil && c.ip.Equal(def) && !c.virtual {
			sc = 0
		}
		return sc
	}
	out := append([]cand(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return score(out[i]) < score(out[j]) })
	return out
}

func isPrivate(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 10 || (v4[0] == 172 && v4[1]&0xf0 == 16) || (v4[0] == 192 && v4[1] == 168)
	}
	return false
}

// defaultRouteIP is the source address the kernel would use toward the
// internet, i.e. the interface of the default route; nil without one.
func defaultRouteIP() net.IP {
	conn, err := probeDial("udp4", "8.8.8.8:80")
	if err != nil {
		return nil
	}
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	_ = conn.Close()
	if !ok || !usable(addr.IP) {
		return nil
	}
	return addr.IP.To4()
}

// enumerate walks up, non-loopback interfaces.
func enumerate() []cand {
	ifaces, err := netInterfaces()
	if err != nil {
		return nil
	}
	var out []cand
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifaceAddrs(ifc)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if usable(ip) {
				out = append(out, cand{ip: ip.To4(), name: ifc.Name, virtual: virtualIface(ifc.Name)})
			}
		}
	}
	return out
}

// probe asks the kernel which source address it would use to reach a target,
// without sending anything. Every failure is expected on some host somewhere
// (no multicast route, no default route, no network at all), so each target
// is tried in turn and a total failure is reported as "no address", not as an
// error worth showing anyone.
func probe() net.IP {
	for _, target := range probeTargets {
		conn, err := probeDial("udp4", target)
		if err != nil {
			continue
		}
		addr, ok := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		if !ok || !usable(addr.IP) {
			continue
		}
		return addr.IP.To4()
	}
	return nil
}
