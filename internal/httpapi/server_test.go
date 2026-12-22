package httpapi

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/demo"
	"github.com/akvarelo/akvarelo/internal/flow"
)

func testServer() *Server {
	return New(Options{
		Config:  config.Default(),
		Store:   demo.New(config.Default().Services),
		Version: "test",
		Mode:    "demo",
	})
}

func get(t *testing.T, s *Server, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: response is not a JSON object: %v", path, err)
	}
	return rec, body
}

func TestHealth(t *testing.T) {
	rec, body := get(t, testServer(), "/api/health")
	if rec.Code != http.StatusOK || body["status"] != "ok" || body["mode"] != "demo" {
		t.Fatalf("unexpected health: %d %+v", rec.Code, body)
	}
}

func TestGraphEndpoint(t *testing.T) {
	rec, body := get(t, testServer(), "/api/graph?window=15m&cluster=none")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	nodes, _ := body["nodes"].([]any)
	edges, _ := body["edges"].([]any)
	if len(nodes) == 0 || len(edges) == 0 {
		t.Fatalf("empty graph: %d nodes, %d edges", len(nodes), len(edges))
	}
	// Without expanded there are only groups - except groups with exactly one
	// active device, which appear as a single node.
	solo := 0
	for _, raw := range nodes {
		n := raw.(map[string]any)
		if n["kind"] == "group" {
			continue
		}
		if n["solo"] != true {
			t.Fatalf("unexpected device node without expanded: %+v", n)
		}
		solo++
	}
	if solo == 0 {
		t.Error("the demo data should contain at least one single address")
	}
}

func TestFlowsTable(t *testing.T) {
	rec, body := get(t, testServer(), "/api/flows?window=15m&limit=50")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	rows, _ := body["rows"].([]any)
	if len(rows) == 0 || len(rows) > 50 {
		t.Fatalf("unexpected row count: %d", len(rows))
	}
	first := rows[0].(map[string]any)
	for _, key := range []string{"srcAddr", "dstAddr", "port", "service", "bytes"} {
		if _, ok := first[key]; !ok {
			t.Errorf("column %q missing: %+v", key, first)
		}
	}
	// by=device resolves everything down to addresses.
	if first["srcAddr"] == "" || first["dstAddr"] == "" {
		t.Errorf("by=device must return addresses: %+v", first)
	}
	// Sorted by bytes, descending.
	prev := first["bytes"].(float64)
	for _, raw := range rows[1:] {
		b := raw.(map[string]any)["bytes"].(float64)
		if b > prev {
			t.Fatal("rows are not sorted by bytes")
		}
		prev = b
	}
}

func TestFlowsByGroup(t *testing.T) {
	_, body := get(t, testServer(), "/api/flows?window=15m&by=group&limit=20")
	rows, _ := body["rows"].([]any)
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	for _, raw := range rows {
		r := raw.(map[string]any)
		if r["srcAddr"] != "" || r["dstAddr"] != "" {
			t.Fatalf("by=group must not return addresses: %+v", r)
		}
		if r["srcGroup"] == "" || r["dstGroup"] == "" {
			t.Fatalf("groups are missing: %+v", r)
		}
	}
}

func TestFlowsCSV(t *testing.T) {
	s := testServer()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/api/flows.csv?window=15m&limit=5&cols=srcAddr,port,dstAddr", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	records, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 6 {
		t.Fatalf("want header + 5 rows, got %d", len(records))
	}
	want := []string{"srcAddr", "port", "dstAddr"}
	for i, col := range want {
		if records[0][i] != col {
			t.Errorf("column %d = %q, want %q", i, records[0][i], col)
		}
	}
}

func TestFlowsBadParameters(t *testing.T) {
	s := testServer()
	for _, path := range []string{
		"/api/flows?by=unsinn",
		"/api/flows?limit=0",
		"/api/flows.csv?cols=nosuchcolumn",
		"/api/flows?window=not-a-duration",
	} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, rec.Code)
		}
	}
}

func TestGroupEndpointIsScoped(t *testing.T) {
	rec, body := get(t, testServer(), "/api/group/IoT?window=15m")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	nodes, _ := body["nodes"].([]any)
	devices := 0
	for _, raw := range nodes {
		n := raw.(map[string]any)
		if n["group"] != "IoT" {
			t.Fatalf("foreign node in the subgraph: %+v", n)
		}
		if n["kind"] == "device" {
			devices++
		}
	}
	if devices == 0 {
		t.Fatal("no devices in the subgraph")
	}
}

func TestBadParameters(t *testing.T) {
	s := testServer()
	for _, path := range []string{
		"/api/graph?window=not-a-duration",
		"/api/graph?port=NoSuchService",
		"/api/graph?from=yesterday",
		"/api/graph?window=-5m",
	} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, rec.Code)
		}
	}
}

func TestParseQuery(t *testing.T) {
	s := testServer()
	r := httptest.NewRequest(http.MethodGet,
		"/api/graph?window=6h&q=dc01&dir=src&port=SMB&expanded=Server-DC,IoT&expanded=DMZ", nil)
	q, err := s.parseQuery(r)
	if err != nil {
		t.Fatal(err)
	}
	if q.Port != 445 {
		t.Errorf("service name not resolved: %d", q.Port)
	}
	if q.Direction != flow.DirSrc || q.Search != "dc01" {
		t.Errorf("wrong filter: %+v", q)
	}
	if got := q.To.Sub(q.From); got != 6*time.Hour {
		t.Errorf("window = %s, want 6h", got)
	}
	for _, name := range []string{"Server-DC", "IoT", "DMZ"} {
		if !q.IsExpanded(name) {
			t.Errorf("group %q missing from expanded", name)
		}
	}
}

// TestWindowIsCapped: an oversized window is clipped to MaxWindow instead of
// flooding the database.
func TestWindowIsCapped(t *testing.T) {
	s := testServer()
	r := httptest.NewRequest(http.MethodGet, "/api/graph?window=2000h", nil)
	q, err := s.parseQuery(r)
	if err != nil {
		t.Fatal(err)
	}
	if got := q.To.Sub(q.From); got != s.cfg.Graph.MaxWindow {
		t.Errorf("window = %s, want %s", got, s.cfg.Graph.MaxWindow)
	}
}

// TestRingsParameter: the ring mode comes from the URL and bad values are
// rejected.
func TestRingsParameter(t *testing.T) {
	s := testServer()
	_, body := get(t, s, "/api/graph?window=15m&rings=scope")
	meta := body["meta"].(map[string]any)
	rings, _ := meta["rings"].([]any)
	if len(rings) != 2 {
		t.Fatalf("rings=scope should yield two rings: %+v", rings)
	}
	last := rings[len(rings)-1].(map[string]any)
	if last["name"] != flow.InternetRing {
		t.Errorf("the internet must be outermost: %+v", last)
	}

	_, body = get(t, s, "/api/graph?window=15m&rings=off")
	meta = body["meta"].(map[string]any)
	if _, ok := meta["rings"]; ok {
		t.Errorf("rings=off must not return rings: %+v", meta["rings"])
	}

	for _, path := range []string{"/api/graph?rings=nonsense", "/api/graph?cluster=nonsense"} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, rec.Code)
		}
	}
}

// TestClusterParameter: the demo topology has two sites, so site clustering
// must produce bubbles with the networks inside them.
func TestClusterParameter(t *testing.T) {
	s := testServer()
	_, body := get(t, s, "/api/graph?window=15m&cluster=site&bubble=cluster:%7Csite:HQ&bubble=cluster:%7Csite:Workshop")
	nodes, _ := body["nodes"].([]any)

	clusters := map[string]bool{}
	clustered := 0
	for _, raw := range nodes {
		n := raw.(map[string]any)
		if n["kind"] == "cluster" {
			clusters[n["label"].(string)] = true
			if n["parent"] != nil {
				t.Errorf("a site bubble must sit at the top level: %+v", n)
			}
		} else if p, ok := n["parent"].(string); ok && strings.HasPrefix(p, "cluster:") {
			clustered++
			if n["scope"] != "internal" {
				t.Errorf("only internal networks get clustered: %+v", n)
			}
		}
	}
	if !clusters["HQ"] || !clusters["Workshop"] {
		t.Fatalf("expected HQ and Workshop bubbles, got %v", clusters)
	}
	if clustered < 4 {
		t.Errorf("only %d networks landed in a bubble", clustered)
	}

	_, body = get(t, s, "/api/graph?window=15m&cluster=none")
	for _, raw := range body["nodes"].([]any) {
		if raw.(map[string]any)["kind"] == "cluster" {
			t.Error("cluster=none must not produce bubbles")
		}
	}
}

// TestFlowsCarrySiteAndRole: the Akvorado network attributes reach the table.
func TestFlowsCarrySiteAndRole(t *testing.T) {
	_, body := get(t, testServer(), "/api/flows?window=15m&by=group&limit=200")
	rows, _ := body["rows"].([]any)
	var withSite int
	for _, raw := range rows {
		r := raw.(map[string]any)
		if r["srcSite"] != "" || r["dstSite"] != "" {
			withSite++
		}
	}
	if withSite == 0 {
		t.Fatal("no row carries a site")
	}
}

// TestAdvancedFilter: the expression narrows the graph and bad syntax comes
// back as a 400 with a position, not a 500.
func TestAdvancedFilter(t *testing.T) {
	s := testServer()

	_, body := get(t, s, "/api/flows?window=15m&by=device&limit=200&"+
		url.QueryEscape("filter")+"="+url.QueryEscape("Port = 445 AND DstGroup = Server-DC"))
	rows, _ := body["rows"].([]any)
	if len(rows) == 0 {
		t.Fatal("the filter matched nothing")
	}
	for _, raw := range rows {
		r := raw.(map[string]any)
		if r["port"].(float64) != 445 || r["dstGroup"] != "Server-DC" {
			t.Fatalf("row does not satisfy the filter: %+v", r)
		}
	}

	// A prefix on an address field.
	_, body = get(t, s, "/api/flows?window=15m&by=device&limit=100&filter="+
		url.QueryEscape("SrcAddr IN 10.20.40.0/24"))
	rows, _ = body["rows"].([]any)
	if len(rows) == 0 {
		t.Fatal("prefix filter matched nothing")
	}
	for _, raw := range rows {
		if addr, _ := raw.(map[string]any)["srcAddr"].(string); !strings.HasPrefix(addr, "10.20.40.") {
			t.Fatalf("address outside the prefix: %q", addr)
		}
	}

	// Service names resolve through the configured table. The cameras talk
	// RTSP inside the IoT group, so this only shows up at device level - on
	// the group graph such traffic is a self-edge and gets dropped.
	_, body = get(t, s, "/api/flows?window=15m&by=device&limit=100&filter="+
		url.QueryEscape("Service = RTSP"))
	rows, _ = body["rows"].([]any)
	if len(rows) == 0 {
		t.Fatal("Service = RTSP matched nothing")
	}
	for _, raw := range rows {
		if r := raw.(map[string]any); r["service"] != "RTSP" {
			t.Fatalf("row is not RTSP: %+v", r)
		}
	}

	// The filter also reaches the graph endpoint and narrows it.
	_, wide := get(t, s, "/api/graph?window=15m")
	_, narrow := get(t, s, "/api/graph?window=15m&filter="+url.QueryEscape("Port = 53"))
	wideEdges := len(wide["edges"].([]any))
	narrowEdges := len(narrow["edges"].([]any))
	if narrowEdges == 0 || narrowEdges >= wideEdges {
		t.Errorf("filtered graph has %d edges, unfiltered %d", narrowEdges, wideEdges)
	}
}

func TestAdvancedFilterErrors(t *testing.T) {
	s := testServer()
	for _, expr := range []string{"Nonsense = 1", "Port = ", "(Port = 445", "Port = abc"} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
			"/api/graph?filter="+url.QueryEscape(expr), nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q: status %d, want 400", expr, rec.Code)
			continue
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body["error"], "filter:") {
			t.Errorf("%q: message does not name the filter: %q", expr, body["error"])
		}
	}
}

func TestFilterFieldsEndpoint(t *testing.T) {
	rec := httptest.NewRecorder()
	testServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/filter/fields", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var fields []struct{ Name, Kind string }
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) < 10 {
		t.Fatalf("only %d fields listed", len(fields))
	}
	for _, f := range fields {
		if f.Name == "" || f.Kind == "" {
			t.Errorf("incomplete field: %+v", f)
		}
	}
}
