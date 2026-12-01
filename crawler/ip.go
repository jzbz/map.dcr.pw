package crawler

import "net"

// unroutableNets lists the special-purpose blocks a crawlable node can never
// legitimately live in. Peers choose what they advertise, so an address in one
// of these would point the crawler at shared, private or reserved space — the
// operator's own network included — and publish any host there that answers.
// Loopback, link-local, multicast and the unspecified address are rejected
// separately by the net.IP predicates in isRoutable.
var unroutableNets = []net.IPNet{
	// IPv4.
	ipNet("0.0.0.0", 8, 32),       // "this network" (RFC 791); Linux treats it as local
	ipNet("10.0.0.0", 8, 32),      // private (RFC 1918)
	ipNet("100.64.0.0", 10, 32),   // shared address space, carrier NAT (RFC 6598)
	ipNet("172.16.0.0", 12, 32),   // private (RFC 1918)
	ipNet("192.0.0.0", 24, 32),    // IETF protocol assignments (RFC 6890)
	ipNet("192.0.2.0", 24, 32),    // TEST-NET-1 documentation (RFC 5737)
	ipNet("192.168.0.0", 16, 32),  // private (RFC 1918)
	ipNet("198.18.0.0", 15, 32),   // benchmarking (RFC 2544)
	ipNet("198.51.100.0", 24, 32), // TEST-NET-2 documentation (RFC 5737)
	ipNet("203.0.113.0", 24, 32),  // TEST-NET-3 documentation (RFC 5737)
	ipNet("240.0.0.0", 4, 32),     // reserved, including broadcast (RFC 1112)

	// IPv6.
	ipNet("100::", 64, 128),       // discard-only (RFC 6666)
	ipNet("64:ff9b::", 96, 128),   // NAT64 well-known prefix (RFC 6052)
	ipNet("64:ff9b:1::", 48, 128), // NAT64 local-use prefix (RFC 8215)
	ipNet("2001::", 32, 128),      // Teredo tunneling (RFC 4380)
	ipNet("2001:10::", 28, 128),   // ORCHID (RFC 4843)
	ipNet("2001:20::", 28, 128),   // ORCHIDv2 (RFC 7343)
	ipNet("2001:db8::", 32, 128),  // documentation (RFC 3849)
	ipNet("2002::", 16, 128),      // 6to4 (RFC 3964)
	ipNet("fc00::", 7, 128),       // unique local (RFC 4193)
	ipNet("fec0::", 10, 128),      // deprecated site-local (RFC 3879)
}

// ipNet returns a net.IPNet struct given the passed IP address string, number
// of one bits to include at the start of the mask, and the total number of bits
// for the mask.
func ipNet(ip string, ones, bits int) net.IPNet {
	return net.IPNet{IP: net.ParseIP(ip), Mask: net.CIDRMask(ones, bits)}
}

func isRoutable(addr net.IP) bool {
	// Reject nil and obviously non-routable addresses. Remote peers control
	// the contents of addr messages, so this cannot assume well-formed input.
	// IsLinkLocalUnicast covers both 169.254.0.0/16 and fe80::/10.
	if addr == nil || addr.IsUnspecified() || addr.IsLoopback() ||
		addr.IsMulticast() || addr.IsLinkLocalUnicast() {
		return false
	}

	for _, n := range unroutableNets {
		if n.Contains(addr) {
			return false
		}
	}

	return true
}
