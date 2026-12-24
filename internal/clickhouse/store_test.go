package clickhouse

import (
	"context"
	"fmt"
	"github.com/akvarelo/akvarelo/internal/networks"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/filter"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
)

// fake answers like ClickHouse's HTTP interface and records the request.
type fake struct {
	queries int
	params  map[string]string
	user    string
	body    string
}

const rows = `{"src":"::ffff:10.20.20.5","dst":"::ffff:10.20.10.10","src_net":"Clients","dst_net":"Server","src_role":"clients","dst_role":"servers","src_site":"HQ","dst_site":"HQ","proto":6,"port":445,"bytes":9000,"packets":10,"flows":3,"first":1765280000,"last":1765280300}
{"src":"::ffff:10.20.20.6","dst":"::ffff:10.20.10.10","src_net":"Clients","dst_net":"Server","src_role":"clients","dst_role":"servers","src_site":"HQ","dst_site":"HQ","proto":6,"port":445,"bytes":1000,"packets":2,"flows":1,"first":1765280100,"last":1765280100}
{"src":"::ffff:10.20.10.10","dst":"::ffff:203.0.113.8","src_net":"Server","dst_net":"","src_role":"servers","dst_role":"","src_site":"HQ","dst_site":"","exporter":"fw01","proto":17,"port":53,"bytes":500,"packets":4,"flows":2,"first":1765280000,"last":1765280200}
`

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.queries++
	f.params = map[string]string{}
	for k, v := range r.URL.Query() {
		f.params[k] = v[0]
	}
	f.user = r.Header.Get("X-ClickHouse-User")
	b, _ := io.ReadAll(r.Body)
	f.body = string(b)
	if strings.Contains(f.body, "LIMIT 0") {
		return
	}
	io.WriteString(w, rows)
}

func newStore(t *testing.T) (*Store, *fake) {
	t.Helper()
	f := &fake{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	s, err := New(config.ClickHouseConfig{
		Addr: srv.URL, Database: "default", Username: "default", Table: "flows", Timeout: 5 * time.Second,
	}, map[int]string{445: "SMB"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, f
}

func query() flow.Query {
	to := time.Unix(1765283600, 0)
	return flow.Query{From: to.Add(-time.Hour), To: to}
}

func TestEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"clickhouse:8123":         "http://clickhouse:8123/",
		"clickhouse":              "http://clickhouse:8123/",
		"http://ch.example:8123/": "http://ch.example:8123/",
	} {
		got, err := endpoint(in)
		if err != nil || got != want {
			t.Errorf("endpoint(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestSpecialGroups(t *testing.T) {
	for addr, want := range map[string]string{
		"::":                 "Unassigned",
		"0.0.0.0":            "Unassigned",
		"255.255.255.255":    "Broadcast",
		"ff02::1:2":          "Multicast",
		"239.255.255.250":    "Multicast",
		"::ffff:224.0.0.251": "Multicast",
		"203.0.113.8":        "203.0.113.0/24",
	} {
		if got := group(addr, "", 0, "", ""); got != want {
			t.Errorf("group(%q) = %q, want %q", addr, got, want)
		}
		if want != "203.0.113.0/24" && !flow.IsInternal(addr) {
			t.Errorf("%s should count as internal", addr)
		}
	}
	if group("239.255.255.250", "SSDP", 0, "", "") != "SSDP" {
		t.Error("an Akvorado network name wins over the special group")
	}
	for _, tc := range []struct {
		addr string
		as   uint32
		name string
		want string
	}{
		{"192.0.2.31", 64500, "Example Transit", "Example Transit (AS64500)"},
		{"192.0.2.31", 64500, "", "AS64500"},
		{"10.0.0.1", 65000, "Private", "10.0.0.0/24"}, // internal stays per /24
		{"203.0.113.8", 0, "", "203.0.113.0/24"},
	} {
		if got := group(tc.addr, "", tc.as, tc.name, ""); got != tc.want {
			t.Errorf("group(%s, AS%d %q) = %q, want %q", tc.addr, tc.as, tc.name, got, tc.want)
		}
	}
}

func TestRejectsBadTable(t *testing.T) {
	if _, err := New(config.ClickHouseConfig{Addr: "x", Database: "default", Table: "flows; DROP"}, nil, nil); err == nil {
		t.Fatal("expected an error for a table name with SQL in it")
	}
}

func TestAggregateGroupsAndCache(t *testing.T) {
	s, f := newStore(t)
	ctx := context.Background()
	q := query()

	aggs, err := s.Aggregate(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if f.params["param_from"] != "1765280000" || f.params["param_to"] != "1765283600" {
		t.Errorf("time params: %v", f.params)
	}
	if f.user != "default" || f.params["database"] != "default" {
		t.Errorf("auth/database: user=%q params=%v", f.user, f.params)
	}
	if !strings.Contains(f.body, "FROM flows") {
		t.Errorf("table not in query: %s", f.body)
	}
	// Collapsed: Clients -> Server on 445 is one edge with both clients summed.
	if len(aggs) != 2 {
		t.Fatalf("want 2 edges, got %d: %+v", len(aggs), aggs)
	}
	top := aggs[0]
	if top.Src.Group != "Clients" || top.Dst.Group != "Server" || top.Port != 445 || top.Proto != "tcp" || top.Bytes != 10000 || top.Flows != 4 {
		t.Errorf("top edge: %+v", top)
	}
	// A public address without AS joins the other providers.
	if aggs[1].Dst.Group != OtherAS {
		t.Errorf("auto group: %+v", aggs[1])
	}

	groups, err := s.Groups(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]flow.GroupInfo{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	if g := byName["Clients"]; g.Devices != 2 || g.Role != "clients" || g.Site != "HQ" || !g.Private || g.Auto {
		t.Errorf("Clients: %+v", g)
	}
	if g := byName[OtherAS]; g.Private {
		t.Errorf("%s: %+v", OtherAS, g)
	}
	if f.queries != 1 {
		t.Errorf("second call should hit the cache, queries=%d", f.queries)
	}

	// Expanded server group: device-level node, unmapped address.
	q.Expanded = map[string]bool{"Server": true}
	aggs, _ = s.Aggregate(ctx, q)
	if aggs[0].Dst.Kind != flow.KindDevice || aggs[0].Dst.Addr != "10.20.10.10" {
		t.Errorf("expanded: %+v", aggs[0])
	}
	peers, _ := s.ServicePeers(ctx, q)
	if len(peers) != 1 || peers[0].Peers != 2 || peers[0].Port != 445 {
		t.Errorf("peers: %+v", peers)
	}
}

func TestFiltersAndSearch(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()

	q := query()
	q.Search = "10.20.20.6"
	q.Direction = flow.DirSrc
	aggs, _ := s.Aggregate(ctx, q)
	if len(aggs) != 1 || aggs[0].Bytes != 1000 {
		t.Errorf("search: %+v", aggs)
	}
	groups, _ := s.GroupsWithDevice(ctx, q)
	if len(groups) != 1 || groups[0] != "Clients" {
		t.Errorf("groups with device: %v", groups)
	}

	q = query()
	expr, err := filter.Parse(`Service = "SMB" AND SrcRole = "clients"`)
	if err != nil {
		t.Fatal(err)
	}
	q.Filter = expr
	aggs, _ = s.Aggregate(ctx, q)
	if len(aggs) != 1 || aggs[0].Port != 445 {
		t.Errorf("filter: %+v", aggs)
	}

	conv, _ := s.Conversations(ctx, query())
	if len(conv) != 3 || conv[0].FirstSeen.Unix() != 1765280000 || conv[0].LastSeen.Unix() != 1765280300 {
		t.Errorf("conversations: %+v", conv)
	}
}

func TestPingAndErrors(t *testing.T) {
	s, f := newStore(t)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.body, "SrcNetName") {
		t.Errorf("ping should check the columns: %s", f.body)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Code: 516. DB::Exception: default: Authentication failed", http.StatusUnauthorized)
	}))
	defer bad.Close()
	s2, _ := New(config.ClickHouseConfig{Addr: bad.URL, Database: "default", Table: "flows", Timeout: time.Second}, nil, nil)
	if err := s2.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "Authentication failed") {
		t.Errorf("want the ClickHouse message in the error, got %v", err)
	}
}

func TestPathsAndExporter(t *testing.T) {
	s, f := newStore(t)
	// Server terminates on the firewall, Clients on the core.
	s.Paths = &netpath.Live{}
	s.Paths.Set(netpath.New(
		[]netip.Prefix{netip.MustParsePrefix("10.20.10.0/24")},
		[]netip.Prefix{netip.MustParsePrefix("10.20.20.0/24")}))
	ctx := context.Background()

	aggs, err := s.Aggregate(ctx, query())
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]uint64{}
	for _, a := range aggs {
		paths[a.Path] += a.Bytes
	}
	if paths[netpath.Firewall] != 10000 || paths[netpath.Internet] != 500 {
		t.Errorf("paths: %v", paths)
	}
	if f.params["param_svc"] == "" || !strings.Contains(f.body, "ExporterName") {
		t.Errorf("query misses service ports or exporter: %v", f.params)
	}

	for expr, want := range map[string]int{
		`Path = "firewall"`:               2,
		`DstGw = "fw" AND SrcGw = "core"`: 2,
		`gw = "ext"`:                      1,
		`Exporter = "fw01"`:               1,
		`Exporter != "fw01"`:              2,
	} {
		q := query()
		if q.Filter, err = filter.Parse(expr); err != nil {
			t.Fatal(expr, err)
		}
		conv, _ := s.Conversations(ctx, q)
		if len(conv) != want {
			t.Errorf("%s: %d conversations, want %d", expr, len(conv), want)
		}
	}
}

func TestASNameFallback(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls++
		// neither the appliance's AS table nor the AS names
		if strings.Contains(string(b), "'asn_prefixes'") {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "Code: 36. DB::Exception: Dictionary (`default.asn_prefixes`) not found")
			return
		}
		if strings.Contains(string(b), "'asns'") {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "Code: 36. DB::Exception: Dictionary (`default.asns`) not found")
			return
		}
		io.WriteString(w, `{"src":"::ffff:10.0.0.1","dst":"::ffff:192.0.2.31","dst_as":64500,"proto":6,"port":443,"bytes":10,"packets":1,"flows":1,"first":1,"last":1}`+"\n")
	}))
	defer srv.Close()
	s, err := New(config.ClickHouseConfig{Addr: srv.URL, Database: "default", Table: "flows", Timeout: 5 * time.Second}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := s.Groups(context.Background(), query())
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, g := range groups {
		names[g.Name] = true
	}
	if !names["AS64500"] || calls != 3 {
		t.Errorf("groups %v after %d calls", names, calls)
	}
	s.mu.Lock()
	s.cache = map[window]cached{}
	s.mu.Unlock()
	if _, err := s.Groups(context.Background(), query()); err != nil || calls != 4 {
		t.Errorf("second load: %v, %d calls (dictionary should not be asked again)", err, calls)
	}
}

// Long windows read the rollup table from the full hour; a missing rollup
// table falls back to the raw flows once and for good.
func TestRollup(t *testing.T) {
	var bodies []string
	var froms []string
	missing := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		froms = append(froms, r.URL.Query().Get("param_from"))
		if missing && strings.Contains(string(b), "FROM flows_1h") {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, "Code: 60. DB::Exception: Unknown table expression identifier 'flows_1h'. (UNKNOWN_TABLE)")
			return
		}
		io.WriteString(w, rows)
	}))
	defer srv.Close()
	s, err := New(config.ClickHouseConfig{Addr: srv.URL, Database: "default", Table: "flows",
		Rollup: "flows_1h", RollupAfter: 6 * time.Hour, Timeout: 5 * time.Second}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.noASNames.Store(true)
	ctx := context.Background()
	to := time.Unix(1765283600+1800, 0)

	if _, err := s.Groups(ctx, flow.Query{From: to.Add(-time.Hour), To: to}); err != nil {
		t.Fatal(err)
	}
	if last := bodies[len(bodies)-1]; !strings.Contains(last, "FROM flows\n") || !strings.Contains(last, "count() AS flows") {
		t.Errorf("short window should read raw flows:\n%s", last)
	}

	if _, err := s.Groups(ctx, flow.Query{From: to.Add(-7 * 24 * time.Hour), To: to}); err != nil {
		t.Fatal(err)
	}
	last := bodies[len(bodies)-1]
	if !strings.Contains(last, "FROM flows_1h") || !strings.Contains(last, "sum(Flows) AS flows") {
		t.Errorf("long window should read the rollup:\n%s", last)
	}
	if want := strconv.FormatInt(to.Add(-7*24*time.Hour).Truncate(time.Hour).Unix(), 10); froms[len(froms)-1] != want {
		t.Errorf("rollup from %s, want the full hour %s", froms[len(froms)-1], want)
	}

	missing = true
	s.Forget()
	if _, err := s.Groups(ctx, flow.Query{From: to.Add(-24 * time.Hour), To: to}); err != nil {
		t.Fatal(err)
	}
	if !s.noRollup.Load() || !strings.Contains(bodies[len(bodies)-1], "FROM flows\n") {
		t.Errorf("missing rollup should fall back to raw flows")
	}
}

// A network added to the list names past flows too, and conversations that
// differ only in Akvorado's older attributes become one.
func TestApplyNetworks(t *testing.T) {
	nets := &networks.Live{}
	nets.Set([]networks.Network{
		{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Name: "Office"},
		{Prefix: netip.MustParsePrefix("192.0.2.0/25"), Name: "Lab", Role: "lab", Site: "Branch"},
	})
	s := &Store{Nets: nets}
	t0 := time.Unix(1000, 0)
	recs := s.applyNetworks([]record{
		{Src: "192.0.2.5", Dst: "198.51.100.1", Port: 443, Bytes: 10, First: t0, Last: t0},
		{Src: "192.0.2.5", Dst: "198.51.100.1", Port: 443, SrcNet: "Lab", Bytes: 5, First: t0.Add(time.Minute), Last: t0.Add(time.Minute)},
		{Src: "192.0.2.200", Dst: "198.51.100.1", Port: 443, Bytes: 1},
		{Src: "203.0.113.2", Dst: "198.51.100.1", Port: 443, SrcNet: "akvorado-only", Bytes: 1},
	})
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3: %+v", len(recs), recs)
	}
	if r := recs[0]; r.SrcNet != "Lab" || r.SrcSite != "Branch" || r.Bytes != 15 || !r.Last.Equal(t0.Add(time.Minute)) {
		t.Errorf("merged record: %+v", r)
	}
	if recs[1].SrcNet != "Office" {
		t.Errorf("most specific prefix: got %q", recs[1].SrcNet)
	}
	if recs[2].SrcNet != "akvorado-only" {
		t.Errorf("fallback to Akvorado's name: got %q", recs[2].SrcNet)
	}
}

func TestFoldAS(t *testing.T) {
	var recs []record
	// seven providers, AS 64501 the largest; a public address without AS;
	// an internal client
	for i := 1; i <= 7; i++ {
		recs = append(recs, record{Src: "10.0.0.1", Dst: fmt.Sprintf("203.0.113.%d", i),
			DstAS: uint32(64500 + i), DstASName: fmt.Sprintf("Net%d", i), Bytes: uint64(1000 - i)})
	}
	recs = append(recs, record{Src: "10.0.0.1", Dst: "198.51.100.7", Bytes: 5000})
	foldAS(recs)
	var got []string
	for _, r := range recs {
		got = append(got, r.flowRecord().Dst.Group)
	}
	want := []string{"Net1 (AS64501)", "Net2 (AS64502)", "Net3 (AS64503)", "Net4 (AS64504)", "Net5 (AS64505)", OtherAS, OtherAS, OtherAS}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("groups %v\nwant   %v", got, want)
	}
	if g := recs[0].flowRecord().Src.Group; g == OtherAS {
		t.Errorf("internal client folded: %s", g)
	}
}

// An opened AS* shows providers; a search for one of them its addresses, and
// the device table always addresses.
func TestOtherASProviders(t *testing.T) {
	var recs []record
	for i := 1; i <= TopAS+moreAS+2; i++ {
		for host := 1; host <= 2; host++ {
			recs = append(recs, record{Src: "10.0.0.1", SrcNet: "Clients", Dst: fmt.Sprintf("203.0.%d.%d", i, host), Port: 443, Proto: "tcp",
				DstAS: uint32(64500 + i), DstASName: fmt.Sprintf("Net%d", i), Bytes: uint64(1000 - i), Flows: 1})
		}
	}
	recs = append(recs, record{Src: "10.0.0.1", SrcNet: "Clients", Dst: "198.51.100.7", Port: 443, Proto: "tcp", Bytes: 5, Flows: 1})
	foldAS(recs)
	src := recordSource{}
	for _, r := range recs {
		src = append(src, r.flowRecord())
	}
	rd := flow.Reader{Source: src}
	q := query()
	q.Expanded = map[string]bool{OtherAS: true}
	devices := func(q flow.Query) map[string]int {
		list, err := rd.Devices(context.Background(), q, map[string]bool{OtherAS: true})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, d := range list {
			out[d.Addr] = d.Addresses
		}
		return out
	}

	got := devices(q)
	if len(got) != moreAS+2 || got["Net6 (AS64506)"] != 2 || got[otherProviders] != 4 || got[unknownAS] != 1 {
		t.Errorf("opened: %d nodes, %v", len(got), got)
	}
	aggs, err := rd.Aggregate(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range aggs {
		if n, ok := got[a.Dst.Addr]; a.Dst.Group == OtherAS && (!ok || n == 0) {
			t.Errorf("edge to %q, which is no provider", a.Dst.Addr)
		}
	}

	q.Search = "Net6 (AS64506)"
	if got := devices(q); len(got) != 2 || got["203.0.6.1"] != 0 {
		t.Errorf("search for a provider: %v", got)
	}
	if groups, _ := rd.GroupsWithDevice(context.Background(), q); len(groups) != 1 || groups[0] != OtherAS {
		t.Errorf("search opens %v", groups)
	}
	q.Search, q.Addresses = "", true
	if got := devices(q); len(got) != 2*(moreAS+2)+1 {
		t.Errorf("by address: %d", len(got))
	}
}

// recordSource is a flow.Source without names.
type recordSource []flow.Record

func (s recordSource) Records(_ context.Context, _ flow.Query, fn func(flow.Record)) error {
	for _, r := range s {
		fn(r)
	}
	return nil
}
func (recordSource) DeviceName(string) string { return "" }
func (recordSource) Gateway(string) string    { return "" }

func (recordSource) DeviceService(string, string, uint16) (string, bool) { return "", false }
