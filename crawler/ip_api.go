package crawler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"
)

type ipAPIResponse struct {
	Status    string  `json:"status"`
	City      string  `json:"city"`
	Region    string  `json:"regionName"`
	Country   string  `json:"country"`
	Continent string  `json:"continent"`
	ISP       string  `json:"isp"`
	Org       string  `json:"org"`
	AS        string  `json:"as"`
	ASName    string  `json:"asname"`
	Lat       float32 `json:"lat"`
	Lon       float32 `json:"lon"`
	Query     string  `json:"query"`
}

const (
	// Plain HTTP because the ip-api free tier does not support HTTPS. The
	// data is public geolocation info, not secrets.
	ipapiurl = "http://ip-api.com/batch?fields=status,city,regionName,country,continent,isp,org,as,asname,lat,lon,query"

	// ipapiBatchSize is the maximum number of IPs accepted per ip-api batch
	// request.
	ipapiBatchSize = 100

	// maxGeoResponseBytes caps how much of an ip-api response is read. A full
	// batch of ipapiBatchSize records is a few tens of KiB; the cap only stops
	// a misbehaving or spoofed responder (the link is plain HTTP) from making
	// the crawler buffer an unbounded body.
	maxGeoResponseBytes = 1 << 20

	// maxGeoLogBytes caps how much of a malformed ip-api response body is
	// logged on JSON decode error.
	maxGeoLogBytes = 256

	// maxGeoRateLimitTTL bounds the X-Ttl sleep duration advertised by
	// ip-api.com (whose free-tier window is 60 seconds) so a spoofed plain-HTTP
	// header cannot stall the crawl loop indefinitely.
	maxGeoRateLimitTTL = 60

	headerGeoRateLimit    = "X-Rl"
	headerGeoRateLimitTTL = "X-Ttl"
)

func (m *Manager) geoIP(ctx context.Context) {
	// Skip the cycle entirely when shutdown has already been requested.
	if ctx.Err() != nil {
		return
	}

	client := http.Client{
		Timeout: time.Second * 10,
		// Never follow redirects on the plain-HTTP geolocation request, so an
		// on-path responder cannot redirect POSTs to loopback or metadata IPs.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	m.mtx.RLock()
	toFind := make([]string, 0, len(m.goodNodes))
	for _, ip := range m.goodNodes {
		node := m.nodes[ip]
		// Only geolocate reachable clearnet nodes: onion nodes have no IP, and
		// unreachable gossipped or historical seed IPs are never plotted on the
		// map and would otherwise burn ip-api quota and stall crawl cycles.
		if node.GeoData == nil && !node.IsOnion() {
			toFind = append(toFind, ip)
		}
	}
	m.mtx.RUnlock()

	if len(toFind) == 0 {
		return
	}

	log.Printf("Missing geo data for %d nodes", len(toFind))

	// Process IPs in batches of at most ipapiBatchSize, the max supported by
	// ip-api. lookupBatch reports whether crawling should continue.
	for batch := range slices.Chunk(toFind, ipapiBatchSize) {
		if !m.lookupBatch(ctx, &client, batch) {
			return
		}
	}
}

// lookupBatch geolocates a single batch of IPs and applies the results. It
// returns false when the caller should stop (context cancelled or an
// unrecoverable error).
func (m *Manager) lookupBatch(ctx context.Context, client *http.Client, batch []string) bool {
	reqData, err := json.Marshal(batch)
	if err != nil {
		log.Printf("json.Marshal error: %v", err)
		return false
	}

	endpoint := m.geoURL
	if endpoint == "" {
		endpoint = ipapiurl
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqData))
	if err != nil {
		log.Printf("http.NewRequestWithContext error: %v", err)
		return false
	}

	res, err := client.Do(req)
	if err != nil {
		log.Printf("client.Do error: %v", err)
		return false
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxGeoResponseBytes+1))
	if err != nil {
		log.Printf("io.ReadAll: %v", err)
		return false
	}
	if len(body) > maxGeoResponseBytes {
		log.Printf("ip-api response exceeds %d bytes (status %s), discarding", maxGeoResponseBytes, res.Status)
		return false
	}

	var geos []ipAPIResponse
	if err := json.Unmarshal(body, &geos); err != nil {
		if res.StatusCode == http.StatusTooManyRequests {
			log.Printf("Unexpectedly hit ip-api rate limit, waiting 60 seconds")
			return sleep(ctx, 60*time.Second)
		}

		preview := body[:min(len(body), maxGeoLogBytes)]
		log.Printf("json.Unmarshal error: %v (status %s): %q", err, res.Status, preview)
		return false
	}

	log.Printf("Got %d geo locations", len(geos))

	// Only apply results for addresses this batch asked about, so a forged
	// or confused reply cannot rewrite the location of any other node.
	requested := make(map[string]struct{}, len(batch))
	for _, ip := range batch {
		requested[ip] = struct{}{}
	}

	// Messages are collected and logged after the lock is released, so a slow
	// log sink never stalls the crawler.
	var notes []string
	m.mtx.Lock()
	for _, geo := range geos {
		if geo.Status != "success" {
			notes = append(notes, fmt.Sprintf("Skipping non-success geo, status: %s, query: %s", geo.Status, geo.Query))
			continue
		}
		if _, ok := requested[geo.Query]; !ok {
			notes = append(notes, fmt.Sprintf("Received geo for unrequested address %s", geo.Query))
			continue
		}

		node, ok := m.nodes[geo.Query]
		if !ok {
			notes = append(notes, fmt.Sprintf("Received geo for non-existing node %s", geo.Query))
			continue
		}
		node.GeoData = &GeoData{
			City:      geo.City,
			Region:    geo.Region,
			Country:   geo.Country,
			Continent: geo.Continent,
			ISP:       geo.ISP,
			Org:       geo.Org,
			AS:        geo.AS,
			ASName:    geo.ASName,
			Lat:       geo.Lat,
			Lon:       geo.Lon,
		}
	}
	m.mtx.Unlock()

	for _, note := range notes {
		log.Print(note)
	}

	// Respect the rate limit advertised in the response headers.
	wait, rateLimited, ok := parseRateLimitWait(res.Header)
	if !ok {
		return false
	}
	if rateLimited {
		log.Printf("Hit ip-api rate limit. Waiting %d seconds", int(wait/time.Second))
		return sleep(ctx, wait)
	}

	return true
}

// parseRateLimitWait parses ip-api's X-Rl and X-Ttl rate-limit headers,
// clamping out-of-range X-Ttl values to maxGeoRateLimitTTL so a spoofed
// plain-HTTP response cannot stall the crawler indefinitely.
func parseRateLimitWait(hdr http.Header) (wait time.Duration, rateLimited, ok bool) {
	remainingReqs, err := strconv.Atoi(hdr.Get(headerGeoRateLimit))
	if err != nil {
		log.Printf("ip-api response missing %s header", headerGeoRateLimit)
		return 0, false, false
	}
	if remainingReqs > 0 {
		return 0, false, true
	}

	timeToWait, err := strconv.Atoi(hdr.Get(headerGeoRateLimitTTL))
	if err != nil {
		log.Printf("ip-api response missing %s header", headerGeoRateLimitTTL)
		return 0, false, false
	}
	if timeToWait < 0 || timeToWait > maxGeoRateLimitTTL {
		log.Printf("ip-api response has out-of-range X-Ttl %d, clamping to %d seconds", timeToWait, maxGeoRateLimitTTL)
		timeToWait = maxGeoRateLimitTTL
	}

	return time.Duration(timeToWait+5) * time.Second, true, true
}

// sleep blocks for d or until ctx is cancelled. It returns false if ctx was
// cancelled, signalling the caller to stop.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
