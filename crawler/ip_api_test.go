package crawler

import (
	"bytes"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRateLimitWait(t *testing.T) {
	tests := []struct {
		name        string
		rl          string
		ttl         string
		wantWait    time.Duration
		wantLimited bool
		wantOK      bool
	}{
		{"remaining quota", "14", "40", 0, false, true},
		{"zero remaining valid ttl", "0", "12", 17 * time.Second, true, true},
		{"negative remaining valid ttl", "-1", "10", 15 * time.Second, true, true},
		{"huge ttl clamped", "0", "2147483647", (maxGeoRateLimitTTL + 5) * time.Second, true, true},
		{"negative ttl clamped", "0", "-100", (maxGeoRateLimitTTL + 5) * time.Second, true, true},
		{"missing X-Rl", "", "10", 0, false, false},
		{"missing X-Ttl when limited", "0", "", 0, false, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hdr := make(http.Header)
			if tc.rl != "" {
				hdr.Set(headerGeoRateLimit, tc.rl)
			}
			if tc.ttl != "" {
				hdr.Set(headerGeoRateLimitTTL, tc.ttl)
			}
			gotWait, gotLimited, gotOK := parseRateLimitWait(hdr)
			if gotOK != tc.wantOK || gotLimited != tc.wantLimited || gotWait != tc.wantWait {
				t.Errorf("parseRateLimitWait(%q, %q) = (%v, %v, %v), want (%v, %v, %v)",
					tc.rl, tc.ttl, gotWait, gotLimited, gotOK, tc.wantWait, tc.wantLimited, tc.wantOK)
			}
		})
	}
}

func TestGeoIPOnlyQueriesGoodClearnetNodes(t *testing.T) {
	const (
		goodIP  = "4.2.2.40"
		deadIP  = "4.2.2.41"
		doneIP  = "4.2.2.42"
		onionCh = 'e'
	)
	onionAddr := onionHost(onionCh)

	var seenBatches [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []string
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		seenBatches = append(seenBatches, batch)
		w.Header().Set(headerGeoRateLimit, "10")
		w.Header().Set(headerGeoRateLimitTTL, "60")
		_ = json.NewEncoder(w).Encode([]ipAPIResponse{
			{Status: "success", Query: goodIP, Country: "Canada"},
		})
	}))
	defer srv.Close()

	m := &Manager{
		geoURL: srv.URL,
		nodes: map[string]*Node{
			goodIP:    {IP: net.ParseIP(goodIP), good: true},
			deadIP:    {IP: net.ParseIP(deadIP), good: false},
			doneIP:    {IP: net.ParseIP(doneIP), good: true, GeoData: &GeoData{Country: "Existing"}},
			onionAddr: {Onion: onionAddr, good: true},
		},
		goodNodes: []string{goodIP, doneIP, onionAddr},
	}

	m.geoIP(t.Context())

	if len(seenBatches) != 1 || len(seenBatches[0]) != 1 || seenBatches[0][0] != goodIP {
		t.Fatalf("geoIP queried %v, want [[%s]]", seenBatches, goodIP)
	}
	if m.nodes[goodIP].GeoData == nil || m.nodes[goodIP].GeoData.Country != "Canada" {
		t.Errorf("good node GeoData = %+v, want Country=Canada", m.nodes[goodIP].GeoData)
	}
	if m.nodes[deadIP].GeoData != nil {
		t.Errorf("dead node received GeoData: %+v", m.nodes[deadIP].GeoData)
	}
}

func TestGeoIPDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	internalTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.Header().Set(headerGeoRateLimit, "10")
		_, _ = w.Write([]byte("[]"))
	}))
	defer internalTarget.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internalTarget.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	const nodeIP = "4.2.2.43"
	m := &Manager{
		geoURL: redirector.URL,
		nodes: map[string]*Node{
			nodeIP: {IP: net.ParseIP(nodeIP), good: true},
		},
		goodNodes: []string{nodeIP},
	}

	m.geoIP(t.Context())

	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", hits)
	}
}

func TestLookupBatchTruncatesAndQuotesDecodeErrorLog(t *testing.T) {
	payload := "line1\nforged-log-line\n" + strings.Repeat("x", 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	const nodeIP = "4.2.2.44"
	m := &Manager{
		geoURL: srv.URL,
		nodes: map[string]*Node{
			nodeIP: {IP: net.ParseIP(nodeIP), good: true},
		},
		goodNodes: []string{nodeIP},
	}

	m.geoIP(t.Context())

	logged := logBuf.String()
	if strings.Contains(logged, "\nforged-log-line") {
		t.Errorf("unquoted newline leaked into log: %q", logged)
	}
	if len(logged) > 1024 {
		t.Errorf("logged error line too long (%d bytes), want truncated", len(logged))
	}
}
