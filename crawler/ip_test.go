package crawler

import (
	"net"
	"testing"
)

func TestIsRoutable(t *testing.T) {
	tests := []struct {
		ip   string
		want bool
	}{
		// Public, routable addresses.
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"2606:4700:4700::1111", true},

		// RFC1918 private IPv4.
		{"10.0.0.1", false},
		{"172.16.5.4", false},
		{"192.168.1.1", false},

		// Other non-routable IPv4.
		{"0.0.0.0", false},
		{"127.0.0.1", false},
		{"169.254.10.10", false}, // link-local
		{"224.0.0.1", false},     // multicast

		// Special-purpose IPv4 blocks, including the edges of each.
		{"0.1.2.3", false},           // "this network"
		{"100.63.255.255", true},     // just below shared address space
		{"100.64.0.7", false},        // shared address space (CGNAT)
		{"100.127.255.255", false},   // top of shared address space
		{"100.128.0.0", true},        // just above it
		{"192.0.0.8", false},         // IETF protocol assignments
		{"192.0.2.1", false},         // TEST-NET-1
		{"198.18.0.1", false},        // benchmarking
		{"198.19.255.255", false},    // top of benchmarking
		{"198.20.0.0", true},         // just above it
		{"198.51.100.1", false},      // TEST-NET-2
		{"203.0.113.1", false},       // TEST-NET-3
		{"240.0.0.1", false},         // reserved
		{"255.255.255.255", false},   // broadcast
		{"::ffff:100.64.0.7", false}, // IPv4-mapped form is still matched

		// Non-routable IPv6.
		{"::", false},                // unspecified
		{"::1", false},               // loopback
		{"fe80::1", false},           // link-local
		{"fc00::1", false},           // unique local (RFC4193)
		{"fec0::1", false},           // deprecated site-local (RFC3879)
		{"100::1", false},            // discard-only (RFC6666)
		{"64:ff9b::10.0.0.1", false}, // NAT64 well-known prefix (RFC6052)
		{"64:ff9b:1::1", false},      // NAT64 local-use prefix (RFC8215)
		{"64:ff9c::1", true},         // just above NAT64 prefixes
		{"2002::1", false},           // 6to4 (RFC3964)
		{"2001::1", false},           // Teredo (RFC4380)
		{"2001:10::1", false},        // ORCHID (RFC4843)
		{"2001:20::1", false},        // ORCHIDv2 (RFC7343)
		{"2001:db8::1", false},       // documentation (RFC3849)
		{"ff02::1", false},           // multicast
	}

	for _, tc := range tests {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("bad test IP %q", tc.ip)
		}
		if got := isRoutable(ip); got != tc.want {
			t.Errorf("isRoutable(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}

	// A nil IP must never be considered routable.
	if isRoutable(nil) {
		t.Error("isRoutable(nil) = true, want false")
	}
}
