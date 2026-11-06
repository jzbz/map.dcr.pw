package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/decred/dcrd/chaincfg/v3"
	"github.com/jzbz/map.dcr.pw/crawler"
)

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
	amgr = mgr
	worldNodesCache.Store(nil)

	router := NewRouter(os.DirFS(".."), os.DirFS("../public"))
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
