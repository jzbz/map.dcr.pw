package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/gin-gonic/gin"
	"github.com/jzbz/map.dcr.pw/crawler"
)

func newTestRouter(mgr *crawler.Manager) *gin.Engine {
	amgr = mgr
	worldNodesCache.Store(nil)
	return NewRouter(os.DirFS(".."), os.DirFS("../public"))
}

func TestSameSnapshot(t *testing.T) {
	a := []*crawler.Node{{}, {}}
	b := []*crawler.Node{a[0], a[1]} // same elements, different backing array
	if !sameSnapshot(a, a) {
		t.Error("a slice is not the same snapshot as itself")
	}
	if sameSnapshot(a, b) {
		t.Error("distinct snapshots with equal contents compared equal")
	}
	if sameSnapshot(a, a[:1]) {
		t.Error("slices of different length compared equal")
	}
	if !sameSnapshot(nil, []*crawler.Node{}) {
		t.Error("empty snapshots compared unequal")
	}
}

// TestRoutes renders every page and JSON route against an empty crawl, so a
// template that fails to parse or execute is caught here rather than in
// production, where gin would send a 200 with a truncated page.
func TestRoutes(t *testing.T) {
	mgr, err := crawler.New(t.TempDir(), chaincfg.MainNetParams(), nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	router := newTestRouter(mgr)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	// Pages must render through to the footer: a template error mid-page
	// still returns 200, just with the rest of the page missing.
	for _, path := range []string{"/", "/all_nodes", "/user_agents", "/node?ip=1.2.3.4"} {
		rec := get(path)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "</html>") {
			t.Errorf("GET %s = %d, complete page = %v", path, rec.Code, strings.Contains(rec.Body.String(), "</html>"))
		}
	}
	for _, path := range []string{"/api/user_agents", "/nodes?pageNumber=1&pageSize=10"} {
		if rec := get(path); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, rec.Code)
		}
	}

	// /world_nodes is served from the per-snapshot cache after the first
	// request; both must carry the same body and content type as c.JSON.
	first, second := get("/world_nodes"), get("/world_nodes")
	for _, rec := range []*httptest.ResponseRecorder{first, second} {
		if rec.Code != http.StatusOK || rec.Body.String() != "[]" {
			t.Errorf("GET /world_nodes = %d %q, want 200 []", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != jsonContentType {
			t.Errorf("Content-Type = %q, want %q", ct, jsonContentType)
		}
	}
	if worldNodesCache.Load() == nil {
		t.Error("world nodes response was not cached")
	}
}

func TestNodeZeroTimestamps(t *testing.T) {
	const (
		neverReached = "4.2.2.20"
		wasOnline    = "4.2.2.21"
	)

	dir := t.TempDir()
	params := chaincfg.MainNetParams()
	dataDir := filepath.Join(dir, params.Name)
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	seen := time.Date(2026, time.June, 15, 12, 30, 0, 0, time.UTC)
	cache := fmt.Sprintf(
		`{%q: {"IP": %q}, %q: {"IP": %q, "LastAttempt": %q, "LastSuccess": %q}}`,
		neverReached, neverReached,
		wasOnline, wasOnline,
		seen.Format(time.RFC3339), seen.Format(time.RFC3339),
	)
	if err := os.WriteFile(filepath.Join(dataDir, "nodes.json"), []byte(cache), 0600); err != nil {
		t.Fatal(err)
	}

	mgr, err := crawler.New(dir, params, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	router := newTestRouter(mgr)

	// A tracked node that has never completed a handshake must not display
	// Go's zero time (year 0001).
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/node?ip="+neverReached, nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "</main>") {
		t.Fatalf("GET /node?ip=%s = %d, incomplete page", neverReached, rec.Code)
	}
	if strings.Contains(body, "01 Jan 0001") {
		t.Errorf("never-online node rendered zero timestamp: found \"01 Jan 0001\" in body")
	}
	if !strings.Contains(body, "Never online") {
		t.Errorf("never-online node missing \"Never online\" indicator")
	}

	// An offline node that was previously online still shows its formatted
	// LastSuccess and LastAttempt timestamps.
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/node?ip="+wasOnline, nil))
	body2 := rec2.Body.String()
	if rec2.Code != http.StatusOK || !strings.Contains(body2, "Last online 15 Jun 2026 12:30 UTC") {
		t.Errorf("previously online node missing formatted LastSuccess timestamp")
	}
}

func TestThemeValidation(t *testing.T) {
	mgr, err := crawler.New(t.TempDir(), chaincfg.MainNetParams(), nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	domain = "map.example.com"
	router := newTestRouter(mgr)

	// Unrecognised theme query must neither set a cookie nor inject a CSS class.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?theme=glow", nil))
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Errorf("invalid theme query set cookies: %+v", cookies)
	}
	if !strings.Contains(rec.Body.String(), `<html lang="en" class="dark">`) {
		t.Errorf("invalid theme query did not fall back to dark class")
	}

	// Unrecognised theme cookie must also fall back to dark.
	reqBadCookie := httptest.NewRequest(http.MethodGet, "/", nil)
	reqBadCookie.AddCookie(&http.Cookie{Name: themeCookieName, Value: "glow"})
	recBadCookie := httptest.NewRecorder()
	router.ServeHTTP(recBadCookie, reqBadCookie)
	if !strings.Contains(recBadCookie.Body.String(), `<html lang="en" class="dark">`) {
		t.Errorf("invalid theme cookie did not fall back to dark class")
	}

	// Valid theme over HTTPS proxy sets HttpOnly, SameSite=Lax, and Secure.
	reqHTTPS := httptest.NewRequest(http.MethodGet, "/?theme=light", nil)
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	recHTTPS := httptest.NewRecorder()
	router.ServeHTTP(recHTTPS, reqHTTPS)
	if !strings.Contains(recHTTPS.Body.String(), `<html lang="en" class="light">`) {
		t.Errorf("valid theme=light did not render light class")
	}
	cookies := recHTTPS.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	ck := cookies[0]
	if ck.Name != themeCookieName || ck.Value != themeLight || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode {
		t.Errorf("unexpected cookie attributes: %+v", ck)
	}

	// Valid theme over plain HTTP omits Secure while keeping HttpOnly and SameSite=Lax.
	recHTTP := httptest.NewRecorder()
	router.ServeHTTP(recHTTP, httptest.NewRequest(http.MethodGet, "/?theme=dark", nil))
	cookiesHTTP := recHTTP.Result().Cookies()
	if len(cookiesHTTP) != 1 || cookiesHTTP[0].Secure || !cookiesHTTP[0].HttpOnly || cookiesHTTP[0].SameSite != http.SameSiteLaxMode {
		t.Errorf("unexpected plain-HTTP cookie: %+v", cookiesHTTP)
	}
}
