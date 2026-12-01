package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"github.com/jzbz/map.dcr.pw/crawler"
)

const appName = "Decred Mapper"

// jsonContentType matches what gin's c.JSON sends, for pre-encoded bodies.
const jsonContentType = "application/json; charset=utf-8"

// themeCookieMaxAge is how long the theme preference persists (one year).
const themeCookieMaxAge = 365 * 24 * 60 * 60

const (
	themeCookieName = "theme"
	themeDark       = "dark"
	themeLight      = "light"

	// defaultTheme is used when the visitor has expressed no preference.
	defaultTheme = themeDark
)

func validTheme(t string) bool {
	return t == themeDark || t == themeLight
}

func isHTTPS(c *gin.Context) bool {
	return c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
}

func getTheme(c *gin.Context) string {
	if theme := c.Query(themeCookieName); validTheme(theme) {
		c.SetSameSite(http.SameSiteLaxMode)
		c.SetCookie(themeCookieName, theme, themeCookieMaxAge, "/", domain, isHTTPS(c), true)
		return theme
	}

	if theme, err := c.Cookie(themeCookieName); err == nil && validTheme(theme) {
		return theme
	}

	return defaultTheme
}

// baseData returns the template data common to every page.
func baseData(c *gin.Context, activePage string) gin.H {
	return gin.H{
		"ActivePage": activePage,
		"Summary":    amgr.GetSummary(),
		"AppName":    appName,
		"Theme":      getTheme(c),
	}
}

func homepage(c *gin.Context) {
	c.HTML(http.StatusOK, "worldmap.html", baseData(c, "WorldMap"))
}

// mapMarker is the minimal node representation needed to plot a marker on the
// world map, plus the few fields shown in its hover tooltip.
type mapMarker struct {
	IP      string  `json:"ip"`
	Lat     float32 `json:"lat"`
	Lon     float32 `json:"lon"`
	V6      bool    `json:"v6"`
	Country string  `json:"country"`
	ASN     string  `json:"asn"`
	UA      string  `json:"ua"`
}

// worldNodesBody is the encoded /world_nodes response for one snapshot, kept
// so the marker list is built and serialised once per crawl cycle instead of
// once per homepage view.
type worldNodesBody struct {
	src  []*crawler.Node // the snapshot's good slice the body was built from
	body []byte
}

var worldNodesCache atomic.Pointer[worldNodesBody]

// sameSnapshot reports whether a and b are the same snapshot slice. Each crawl
// cycle publishes a freshly allocated, never-modified slice, so the identity of
// its backing array identifies the snapshot. Holding src in the cache keeps
// that array alive, so its address cannot be reused by a later snapshot.
func sameSnapshot(a, b []*crawler.Node) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func worldNodes(c *gin.Context) {
	nodes := amgr.AllGoodNodes()
	if cached := worldNodesCache.Load(); cached != nil && sameSnapshot(cached.src, nodes) {
		c.Data(http.StatusOK, jsonContentType, cached.body)
		return
	}

	markers := make([]mapMarker, 0, len(nodes))
	for _, n := range nodes {
		if n.GeoData == nil {
			continue
		}
		markers = append(markers, mapMarker{
			IP:      n.Address(),
			Lat:     n.GeoData.Lat,
			Lon:     n.GeoData.Lon,
			V6:      n.IsV6(),
			Country: n.GeoData.Country,
			ASN:     n.GeoData.ASName,
			UA:      n.UserAgent,
		})
	}
	body, err := json.Marshal(markers)
	if err != nil {
		log.Printf("Failed to encode world nodes: %v", err)
		c.Status(http.StatusInternalServerError)
		return
	}
	// Concurrent misses may each build the body; they produce the same bytes,
	// so whichever store lands last is as good as any other.
	worldNodesCache.Store(&worldNodesBody{src: nodes, body: body})
	c.Data(http.StatusOK, jsonContentType, body)
}

func userAgents(c *gin.Context) {
	c.HTML(http.StatusOK, "user_agents.html", baseData(c, "UserAgents"))
}

func list(c *gin.Context) {
	count, nodes := amgr.PageOfNodes(0, 10)
	data := baseData(c, "AllNodes")
	data["Nodes"] = nodes
	data["GoodCount"] = count
	c.HTML(http.StatusOK, "list.html", data)
}

func node(c *gin.Context) {
	ip := c.Query("ip")
	node, good, ok := amgr.GetNode(ip)
	data := baseData(c, "")
	data["Good"] = good
	data["Node"] = node
	data["OK"] = ok
	data["SearchIP"] = ip
	c.HTML(http.StatusOK, "node.html", data)
}
