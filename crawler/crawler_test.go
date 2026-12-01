package crawler

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/decred/dcrd/wire"
)

// newTestManager builds a Manager whose good set is the given nodes and
// publishes the snapshot, as a crawl cycle would.
func newTestManager(good []*Node) *Manager {
	m := &Manager{nodes: make(map[string]*Node)}
	for _, n := range good {
		n.good = true
		key := n.Address()
		m.nodes[key] = n
		m.goodNodes = append(m.goodNodes, key)
	}
	m.rebuildSnapshot()
	return m
}

func geoNode(ip, country, asName string) *Node {
	return &Node{
		IP:      net.ParseIP(ip),
		GeoData: &GeoData{Country: country, ASName: asName},
	}
}

func TestGetSummaryEmpty(t *testing.T) {
	// A manager with no good nodes must not panic (no divide-by-zero) and
	// returns a zero-value summary.
	m := newTestManager(nil)
	s := m.GetSummary()
	if s.GoodCount != 0 || len(s.CountryCounts) != 0 || len(s.AS) != 0 {
		t.Fatalf("expected empty summary, got %+v", s)
	}
}

func TestGetSummaryCounts(t *testing.T) {
	m := newTestManager([]*Node{
		geoNode("8.8.8.8", "United States", "Google"),
		geoNode("1.1.1.1", "United States", "Cloudflare"),
		geoNode("2606:4700::1", "Germany", "Cloudflare"),
		{IP: net.ParseIP("9.9.9.9")}, // good but no geo data yet
	})
	s := m.GetSummary()

	if s.GoodCount != 4 {
		t.Errorf("GoodCount = %d, want 4", s.GoodCount)
	}
	if s.IP4 != 3 || s.IP6 != 1 {
		t.Errorf("IP4/IP6 = %d/%d, want 3/1", s.IP4, s.IP6)
	}

	// Countries sorted by count descending: US (2) before Germany (1).
	if len(s.CountryCounts) != 2 {
		t.Fatalf("CountryCounts len = %d, want 2", len(s.CountryCounts))
	}
	us := s.CountryCounts[0]
	if us.Value != "United States" || us.Count != 2 {
		t.Errorf("top country = %s (%d), want United States (2)", us.Value, us.Count)
	}
	// AbsPercent is relative to the 4 good nodes; RelPercent to the most
	// populous country (US itself => 100).
	if us.AbsPercent != 50 {
		t.Errorf("US AbsPercent = %d, want 50", us.AbsPercent)
	}
	if us.RelPercent != 100 {
		t.Errorf("US RelPercent = %d, want 100", us.RelPercent)
	}
}

func TestSummaryTieBreak(t *testing.T) {
	// Equal counts must order deterministically by value (ascending), so the
	// displayed list does not reshuffle between crawl cycles.
	m := newTestManager([]*Node{
		geoNode("1.1.1.1", "Zedland", "X"),
		geoNode("2.2.2.2", "Andorra", "Y"),
	})
	cc := m.GetSummary().CountryCounts
	if len(cc) != 2 {
		t.Fatalf("want 2 countries, got %d", len(cc))
	}
	if cc[0].Value != "Andorra" || cc[1].Value != "Zedland" {
		t.Errorf("tie-break order = [%q, %q], want [Andorra, Zedland]", cc[0].Value, cc[1].Value)
	}
}

func TestPageOfNodesClamping(t *testing.T) {
	m := newTestManager([]*Node{
		geoNode("10.0.0.5", "", ""), // not routable, but PageOfNodes doesn't filter
		geoNode("8.8.8.8", "", ""),
		geoNode("1.1.1.1", "", ""),
		geoNode("9.9.9.9", "", ""),
		geoNode("4.4.4.4", "", ""),
	})

	tests := []struct {
		name        string
		first, last int
		wantCount   int
		wantLen     int
	}{
		{"first page", 0, 2, 5, 2},
		{"partial last page", 4, 14, 5, 1},
		{"entirely past end", 10, 20, 5, 0},
		{"negative first clamps to 0", -5, 2, 5, 2},
		{"last before first clamps", 3, 1, 5, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			count, nodes := m.PageOfNodes(tc.first, tc.last)
			if count != tc.wantCount {
				t.Errorf("count = %d, want %d", count, tc.wantCount)
			}
			if len(nodes) != tc.wantLen {
				t.Errorf("len = %d, want %d", len(nodes), tc.wantLen)
			}
		})
	}
}

func TestSnapshotStableOrder(t *testing.T) {
	// Nodes are inserted out of order; the snapshot must sort them by IP so
	// pagination is consistent between requests.
	m := newTestManager([]*Node{
		geoNode("9.9.9.9", "", ""),
		geoNode("1.1.1.1", "", ""),
		geoNode("8.8.8.8", "", ""),
	})
	_, nodes := m.PageOfNodes(0, 3)
	got := make([]string, len(nodes))
	for i, n := range nodes {
		got[i] = n.IP.String()
	}
	want := []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestPruneNodes(t *testing.T) {
	now := time.Now()
	old := now.Add(-pruneTimeout - time.Minute)
	onion := "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwx.onion"

	const (
		fresh  = "4.2.2.1" // recently seen: kept
		stale  = "4.2.2.2" // unseen past pruneTimeout: pruned
		inGood = "4.2.2.3" // stale but in the good set: kept
	)

	m := &Manager{nodes: map[string]*Node{
		fresh:  {IP: net.ParseIP(fresh), LastSeen: now},
		stale:  {IP: net.ParseIP(stale), LastSeen: old},
		inGood: {IP: net.ParseIP(inGood), LastSeen: old, good: true},
		onion:  {Onion: onion, LastSeen: old}, // onion: never pruned
	}}
	m.goodNodes = []string{inGood}

	m.pruneNodes()

	for _, key := range []string{fresh, inGood, onion} {
		if _, ok := m.nodes[key]; !ok {
			t.Errorf("%s was pruned, want kept", key)
		}
	}
	if _, ok := m.nodes[stale]; ok {
		t.Errorf("%s was kept, want pruned", stale)
	}
}

func TestAddAddressesRefreshesAndCaps(t *testing.T) {
	const (
		known   = "4.2.2.4" // already in the map
		unknown = "4.2.2.5" // new to the map
		overCap = "4.2.2.6" // offered once the map is full
	)

	m := &Manager{nodes: make(map[string]*Node)}
	old := time.Now().Add(-time.Hour)
	m.nodes[known] = &Node{IP: net.ParseIP(known), LastSeen: old}

	if added := m.AddAddresses([]net.IP{net.ParseIP(known), net.ParseIP(unknown)}); added != 1 {
		t.Fatalf("added = %d, want 1", added)
	}
	if !m.nodes[known].LastSeen.After(old) {
		t.Error("re-advertised node's LastSeen was not refreshed")
	}
	if m.nodes[unknown].LastSeen.IsZero() {
		t.Error("new node has no LastSeen")
	}

	// Fill to the cap; further new addresses are refused.
	for i := len(m.nodes); i < maxNodes; i++ {
		key := "pad-" + strconv.Itoa(i)
		m.nodes[key] = &Node{}
	}
	if added := m.AddAddresses([]net.IP{net.ParseIP(overCap)}); added != 0 {
		t.Errorf("added = %d at the cap, want 0", added)
	}
}

func TestDeserializePeersInvalidEntries(t *testing.T) {
	validOnion := onionHost('c')
	upperOnion := strings.ToUpper(onionHost('d'))

	tests := []struct {
		name     string
		contents string
		want     []string // keys expected to survive
	}{
		{"top-level null", `null`, nil},
		{"null value", `{"4.2.2.7": null, "4.2.2.8": {"IP": "4.2.2.8"}}`, []string{"4.2.2.8"}},
		{"key not its address", `{"4.2.2.7": {"IP": "4.2.2.8"}, "4.2.2.9": {}}`, nil},
		{"nil IP with literal <nil> key", `{"<nil>": {}}`, nil},
		{"unroutable loopback and CGNAT IPs", `{"127.0.0.1": {"IP": "127.0.0.1"}, "100.64.0.9": {"IP": "100.64.0.9"}}`, nil},
		{"invalid non-onion hostname", `{"evil.example": {"Onion": "evil.example"}}`, nil},
		{"non-canonical uppercase onion", fmt.Sprintf(`{%q: {"Onion": %q}}`, upperOnion, upperOnion), nil},
		{"dual IP and onion node", fmt.Sprintf(`{%q: {"IP": "4.2.2.11", "Onion": %q}}`, validOnion, validOnion), nil},
		{"valid onion survives", fmt.Sprintf(`{%q: {"Onion": %q}}`, validOnion, validOnion), []string{validOnion}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), peersFilename)
			if err := os.WriteFile(path, []byte(tc.contents), 0600); err != nil {
				t.Fatal(err)
			}
			m := &Manager{nodes: make(map[string]*Node), peersFile: path}
			if err := m.deserializePeers(); err != nil {
				t.Fatalf("deserializePeers: %v", err)
			}
			if m.nodes == nil {
				t.Fatal("nodes map is nil")
			}
			if len(m.nodes) != len(tc.want) {
				t.Fatalf("got %d nodes, want %d", len(m.nodes), len(tc.want))
			}
			for _, key := range tc.want {
				node, ok := m.nodes[key]
				if !ok {
					t.Fatalf("%s missing", key)
				}
				if node.LastSeen.IsZero() {
					t.Errorf("%s: LastSeen not backfilled", key)
				}
			}
			// The crawler must be able to use the result without panicking.
			m.AddAddresses([]net.IP{net.ParseIP("4.2.2.10")})
		})
	}
}

func TestDeserializePeersCapsAtMaxNodes(t *testing.T) {
	var b strings.Builder
	b.WriteByte('{')
	const total = maxNodes + 5
	for i := range total {
		if i > 0 {
			b.WriteByte(',')
		}
		// Generate distinct routable IPv4 addresses in 11.x.y.z.
		ip := fmt.Sprintf("11.%d.%d.%d", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
		fmt.Fprintf(&b, "%q:{\"IP\":%q}", ip, ip)
	}
	b.WriteByte('}')

	path := filepath.Join(t.TempDir(), peersFilename)
	if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	m := &Manager{nodes: make(map[string]*Node), peersFile: path}
	if err := m.deserializePeers(); err != nil {
		t.Fatalf("deserializePeers: %v", err)
	}
	if len(m.nodes) != maxNodes {
		t.Fatalf("loaded %d nodes, want capped at %d", len(m.nodes), maxNodes)
	}
}

func TestCheckNodesBoundedPasses(t *testing.T) {
	const seed = "4.2.2.30"
	var probes atomic.Int32
	var nextOctet atomic.Int32
	nextOctet.Store(1)

	m := &Manager{
		netParams: chaincfg.MainNetParams(),
		nodes: map[string]*Node{
			seed: {IP: net.ParseIP(seed)},
		},
	}
	m.probeFunc = func(_ context.Context, tgt target) {
		probes.Add(1)
		m.Bad(tgt.key, "simulated", nil)
		// Every probe adds a brand-new unprobed address; without a pass cap
		// checkNodes would loop forever.
		n := nextOctet.Add(1)
		m.AddAddresses([]net.IP{net.IPv4(12, 0, 0, byte(n))})
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m.checkNodes(ctx)

	if ctx.Err() != nil {
		t.Fatalf("checkNodes did not terminate before deadline: %v", ctx.Err())
	}
	// Pass 1 probes the seed (1), pass 2 probes the first discovered node (1),
	// pass 3 probes the second discovered node (1), then stops at maxCrawlPasses.
	if got := probes.Load(); got != maxCrawlPasses {
		t.Fatalf("probes = %d, want %d", got, maxCrawlPasses)
	}
}

func TestStaleTargetsFixedCutoff(t *testing.T) {
	const addr = "4.2.2.31"
	cutoff := time.Now().Add(-staleTimeout)
	m := &Manager{
		netParams: chaincfg.MainNetParams(),
		nodes: map[string]*Node{
			// Probed slightly after cutoff (even if >staleTimeout before a later
			// time.Now()) must not be re-selected against the same cycle cutoff.
			addr: {IP: net.ParseIP(addr), LastAttempt: cutoff.Add(time.Second)},
		},
	}
	if got := m.staleTargets(cutoff); len(got) != 0 {
		t.Fatalf("staleTargets returned %d targets, want 0", len(got))
	}
}

func TestTestPeerEarlyDisconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}()

	const key = "4.2.2.32"
	m := &Manager{
		netParams: chaincfg.MainNetParams(),
		nodes: map[string]*Node{
			key: {IP: net.ParseIP(key), good: true},
		},
		goodNodes: []string{key},
	}

	start := time.Now()
	m.testPeer(t.Context(), target{key: key, dialAddr: ln.Addr().String()})
	elapsed := time.Since(start)

	if elapsed >= 2*time.Second {
		t.Fatalf("testPeer took %v on immediate disconnect, want <2s (not full %v timeout)", elapsed, nodeTimeout)
	}
	if _, good, ok := m.GetNode(key); !ok || good {
		t.Errorf("node good = %v (ok=%v), want false (ok=true)", good, ok)
	}
}

func TestTestPeerCapsAddrsPerProbe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	params := chaincfg.MainNetParams()
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		// Complete Decred version/verack handshake.
		inMsg, _, err := wire.ReadMessage(conn, wire.ProtocolVersion, params.Net)
		if err != nil {
			return
		}
		inVer, ok := inMsg.(*wire.MsgVersion)
		if !ok {
			return
		}
		pver := uint32(inVer.ProtocolVersion)
		localAddr := wire.NewNetAddressIPPort(net.IPv4(127, 0, 0, 1), 9108, wire.SFNodeNetwork)
		ver := wire.NewMsgVersion(localAddr, localAddr, 42, 0)
		ver.ProtocolVersion = inVer.ProtocolVersion
		if err := wire.WriteMessage(conn, ver, pver, params.Net); err != nil {
			return
		}
		// Pipeline VerAck + 3 MsgAddr frames (700 routable IPs each = 2,100
		// total) in a single TCP write to exercise the per-probe address cap.
		var burst bytes.Buffer
		if err := wire.WriteMessage(&burst, wire.NewMsgVerAck(), pver, params.Net); err != nil {
			return
		}
		for frame := range 3 {
			msg := wire.NewMsgAddr()
			for i := range 700 {
				ip := net.IPv4(13, byte(frame), byte(i>>8), byte(i&0xff))
				_ = msg.AddAddress(wire.NewNetAddressIPPort(ip, 9108, wire.SFNodeNetwork))
			}
			if err := wire.WriteMessage(&burst, msg, pver, params.Net); err != nil {
				return
			}
		}
		if _, err := conn.Write(burst.Bytes()); err != nil {
			return
		}
		// Keep the socket open until testPeer disconnects after reading.
		var drain [64]byte
		for {
			if _, err := conn.Read(drain[:]); err != nil {
				return
			}
		}
	}()

	const key = "4.2.2.33"
	m := &Manager{
		netParams: params,
		nodes: map[string]*Node{
			key: {IP: net.ParseIP(key)},
		},
	}

	m.testPeer(t.Context(), target{key: key, dialAddr: ln.Addr().String()})
	<-peerDone

	m.mtx.RLock()
	got := len(m.nodes) - 1 // exclude the probed node itself
	m.mtx.RUnlock()

	if got == 0 {
		t.Fatal("expected peer addresses to be added, got 0")
	}
	if got > maxAddrsPerPeer {
		t.Fatalf("single peer added %d addresses, want <= %d", got, maxAddrsPerPeer)
	}
}

func TestAcceptPeerAddrsBudget(t *testing.T) {
	m := &Manager{nodes: make(map[string]*Node)}
	var budget atomic.Int32
	budget.Store(maxAddrsPerPeer)

	mkList := func(frame, count int) []*wire.NetAddress {
		out := make([]*wire.NetAddress, count)
		for i := range count {
			ip := net.IPv4(14, byte(frame), byte(i>>8), byte(i&0xff))
			out[i] = wire.NewNetAddressIPPort(ip, 9108, wire.SFNodeNetwork)
		}
		return out
	}

	if got := m.acceptPeerAddrs(&budget, mkList(0, 700)); got != 700 {
		t.Fatalf("first frame added %d, want 700", got)
	}
	if got := m.acceptPeerAddrs(&budget, mkList(1, 700)); got != maxAddrsPerPeer-700 {
		t.Fatalf("second frame added %d, want %d", got, maxAddrsPerPeer-700)
	}
	if got := m.acceptPeerAddrs(&budget, mkList(2, 700)); got != 0 {
		t.Fatalf("third frame after budget exhausted added %d, want 0", got)
	}
	if len(m.nodes) != maxAddrsPerPeer {
		t.Fatalf("total nodes = %d, want %d", len(m.nodes), maxAddrsPerPeer)
	}
}
