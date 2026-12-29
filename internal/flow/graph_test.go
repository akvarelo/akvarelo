package flow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

// fakeStore returns fixed results so the builder can be tested in isolation.
type fakeStore struct {
	groups  []GroupInfo
	devices map[string][]DeviceInfo
	aggs    []Agg
	peers   []PeerCount
	hits    []string
}

func (f *fakeStore) Aggregate(context.Context, Query) ([]Agg, error) {
	for i := range f.aggs {
		if a := &f.aggs[i]; a.Service == "" {
			a.Service = ServiceName(testServices, a.Port, a.Proto)
		}
	}
	return f.aggs, nil
}
func (f *fakeStore) Groups(context.Context, Query) ([]GroupInfo, error) {
	return f.groups, nil
}
func (f *fakeStore) Devices(_ context.Context, _ Query, groups map[string]bool) ([]DeviceInfo, error) {
	var out []DeviceInfo
	for _, g := range slices.Sorted(maps.Keys(groups)) {
		out = append(out, f.devices[g]...)
	}
	return out, nil
}
func (f *fakeStore) ServicePeers(context.Context, Query) ([]PeerCount, error) {
	for i := range f.peers {
		if p := &f.peers[i]; p.Service == "" {
			p.Service = ServiceName(testServices, p.Port, p.Proto)
		}
	}
	return f.peers, nil
}
func (f *fakeStore) GroupsWithDevice(context.Context, Query) ([]string, error) {
	return f.hits, nil
}
func (f *fakeStore) Ping(context.Context) error { return nil }
func (f *fakeStore) Close() error               { return nil }

var testServices = map[int]string{53: "DNS", 445: "SMB", 443: "HTTPS"}

func testBuilder() Builder {
	return Builder{
		Services:     testServices,
		RoleMinPeers: 3,
		RoleMaxPort:  1024,
		MaxEdges:     100,
		MaxNodes:     100,
	}
}

func TestAutoGroup(t *testing.T) {
	cases := map[string]string{
		"10.20.30.44":    "10.20.30.0/24",
		"203.0.113.8":    "203.0.113.0/24",
		"2001:db8::1":    "2001:db8::/64",
		"not-an-address": "not-an-address",
	}
	for in, want := range cases {
		if got := AutoGroup(in); got != want {
			t.Errorf("AutoGroup(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQueryValidate(t *testing.T) {
	var q Query
	if err := q.Validate(); err != nil {
		t.Fatalf("an empty query should get defaults: %v", err)
	}
	if q.Direction != DirAny || q.Expanded == nil || !q.From.Before(q.To) {
		t.Fatalf("defaults not applied: %+v", q)
	}

	bad := Query{From: time.Now(), To: time.Now().Add(-time.Hour)}
	if err := bad.Validate(); err == nil {
		t.Fatal("a reversed time window must be an error")
	}
}

func TestServiceNameFallback(t *testing.T) {
	if got := ServiceName(testServices, 445, "tcp"); got != "SMB" {
		t.Errorf("known port: %q", got)
	}
	if got := ServiceName(testServices, 9999, "tcp"); got != "tcp/9999" {
		t.Errorf("unknown port: %q", got)
	}
}

// TestBuildCollapsed checks the group level: two ports collapse into one
// edge and the label names the largest service.
func TestBuildCollapsed(t *testing.T) {
	grp := func(n string) NodeKey { return NodeKey{Kind: KindGroup, Group: n} }
	store := &fakeStore{
		groups: []GroupInfo{{Name: "Clients", Devices: 20}, {Name: "Server", Devices: 3}},
		aggs: []Agg{
			{Src: grp("Clients"), Dst: grp("Server"), Port: 445, Proto: "tcp", Bytes: 900, Packets: 9, Flows: 3},
			{Src: grp("Clients"), Dst: grp("Server"), Port: 53, Proto: "udp", Bytes: 100, Packets: 2, Flows: 5},
		},
	}
	g, err := testBuilder().Build(context.Background(), store, Query{}, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Edges) != 1 {
		t.Fatalf("want 1 edge, got %d", len(g.Edges))
	}
	e := g.Edges[0]
	if e.Bytes != 1000 || e.Flows != 8 {
		t.Errorf("sums are wrong: %+v", e)
	}
	if e.Label != "SMB +1" {
		t.Errorf("label = %q, want \"SMB +1\"", e.Label)
	}
	if len(e.Services) != 2 || e.Services[0].Name != "SMB" {
		t.Errorf("services are not sorted by bytes: %+v", e.Services)
	}
	if len(g.Nodes) != 2 {
		t.Errorf("want 2 nodes, got %d", len(g.Nodes))
	}
}

// TestBuildExpandedRoles checks compound nodes and the role heuristic.
func TestBuildExpandedRoles(t *testing.T) {
	dev := func(g, a string) NodeKey { return NodeKey{Kind: KindDevice, Group: g, Addr: a} }
	store := &fakeStore{
		groups: []GroupInfo{{Name: "Server", Devices: 2}, {Name: "Clients", Devices: 5}},
		devices: map[string][]DeviceInfo{
			"Server": {
				{Addr: "10.0.0.1", Group: "Server", Name: "srv01"},
				{Addr: "10.0.0.2", Group: "Server"},
			},
		},
		aggs: []Agg{
			{Src: NodeKey{Kind: KindGroup, Group: "Clients"}, Dst: dev("Server", "10.0.0.1"), Port: 445, Bytes: 500, Flows: 4},
			{Src: dev("Server", "10.0.0.2"), Dst: NodeKey{Kind: KindGroup, Group: "Clients"}, Port: 443, Bytes: 200, Flows: 1},
		},
		peers: []PeerCount{
			{Addr: "10.0.0.1", Port: 445, Peers: 7},   // server
			{Addr: "10.0.0.2", Port: 443, Peers: 1},   // too few peers
			{Addr: "10.0.0.2", Port: 51515, Peers: 9}, // high port without a name
		},
	}
	q := Query{Expanded: map[string]bool{"Server": true}}
	g, err := testBuilder().Build(context.Background(), store, q, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}

	byID := map[string]Node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	srv, ok := byID["dev:10.0.0.1"]
	if !ok {
		t.Fatal("device 10.0.0.1 is missing")
	}
	if srv.Role != RoleServer || len(srv.Ports) != 1 || srv.Ports[0] != "SMB" {
		t.Errorf("wrong role: %+v", srv)
	}
	if srv.Parent != "grp:Server" || srv.Label != "srv01" {
		t.Errorf("wrong compound or label: %+v", srv)
	}
	if other := byID["dev:10.0.0.2"]; other.Role != RoleClient {
		t.Errorf("10.0.0.2 should be a client: %+v", other)
	}
	if parent, ok := byID["grp:Server"]; !ok || !parent.Expanded {
		t.Errorf("group node missing or not expanded: %+v", parent)
	}
	if _, ok := byID["grp:Clients"]; !ok {
		t.Error("the collapsed peer is missing")
	}
}

// TestBuildDropsSelfEdges makes sure traffic inside a collapsed group does
// not produce a loop.
func TestBuildDropsSelfEdges(t *testing.T) {
	grp := NodeKey{Kind: KindGroup, Group: "Clients"}
	store := &fakeStore{
		groups: []GroupInfo{{Name: "Clients", Devices: 9}},
		aggs:   []Agg{{Src: grp, Dst: grp, Port: 445, Bytes: 10, Flows: 1}},
	}
	g, err := testBuilder().Build(context.Background(), store, Query{}, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Edges) != 0 {
		t.Errorf("loop was not removed: %+v", g.Edges)
	}
	if len(g.Nodes) != 0 {
		t.Errorf("a group without edges should disappear: %+v", g.Nodes)
	}
}

// TestSoloGroupBecomesDevice: a group with exactly one active device is drawn
// as a single node, not as a hull around one device.
func TestSoloGroupBecomesDevice(t *testing.T) {
	store := &fakeStore{
		groups: []GroupInfo{
			{Name: "Clients", Devices: 12, Private: true},
			{Name: "203.0.113.0/24", Devices: 1, Auto: true},
		},
		devices: map[string][]DeviceInfo{
			"203.0.113.0/24": {{Addr: "203.0.113.8", Group: "203.0.113.0/24"}},
		},
		aggs: []Agg{{
			Src:   NodeKey{Kind: KindGroup, Group: "Clients"},
			Dst:   NodeKey{Kind: KindDevice, Group: "203.0.113.0/24", Addr: "203.0.113.8"},
			Port:  53,
			Bytes: 400,
			Flows: 9,
		}},
	}
	g, err := testBuilder().Build(context.Background(), store, Query{}, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	if _, ok := byID["grp:203.0.113.0/24"]; ok {
		t.Error("a group with one device must not get a node of its own")
	}
	dev, ok := byID["dev:203.0.113.8"]
	if !ok {
		t.Fatal("solo device is missing")
	}
	if !dev.Solo || dev.Parent != "" {
		t.Errorf("solo device still sits in a hull: %+v", dev)
	}
	if dev.Scope != ScopeExternal {
		t.Errorf("203.0.113.8 must be in the outer ring, is %q", dev.Scope)
	}
	if grp := byID["grp:Clients"]; grp.Scope != ScopeInternal {
		t.Errorf("a private network must be inside, is %q", grp.Scope)
	}
	// A solo group does not count as expanded - it is no longer a group.
	for _, name := range g.Meta.Expanded {
		if name == "203.0.113.0/24" {
			t.Error("a solo group must not be reported as expanded")
		}
	}
}

// TestSearchOpensDeviceGroup: when the search hits a device, its group opens
// by itself.
func TestSearchOpensDeviceGroup(t *testing.T) {
	store := &fakeStore{
		groups: []GroupInfo{{Name: "Server", Devices: 4, Private: true}},
		devices: map[string][]DeviceInfo{
			"Server": {{Addr: "10.0.0.1", Group: "Server", Name: "dc01"}},
		},
		hits: []string{"Server"},
		aggs: []Agg{{
			Src:   NodeKey{Kind: KindDevice, Group: "Server", Addr: "10.0.0.1"},
			Dst:   NodeKey{Kind: KindGroup, Group: "Clients"},
			Port:  53,
			Bytes: 10,
			Flows: 1,
		}},
	}
	g, err := testBuilder().Build(context.Background(), store, Query{Search: "dc01"}, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, n := range g.Nodes {
		if n.ID == "dev:10.0.0.1" && n.Parent == "grp:Server" {
			found = true
		}
	}
	if !found {
		t.Error("searching for a device must expand its group")
	}
	if len(g.Meta.Expanded) != 1 || g.Meta.Expanded[0] != "Server" {
		t.Errorf("Meta.Expanded = %v", g.Meta.Expanded)
	}
}

// TestBuildTruncates checks truncation of large graphs.
func TestBuildTruncates(t *testing.T) {
	store := &fakeStore{}
	for i := range 10 {
		store.groups = append(store.groups, GroupInfo{Name: string(rune('a' + i)), Devices: 4})
		store.aggs = append(store.aggs, Agg{
			Src:   NodeKey{Kind: KindGroup, Group: string(rune('a' + i))},
			Dst:   NodeKey{Kind: KindGroup, Group: "ziel"},
			Port:  443,
			Bytes: uint64(i + 1),
			Flows: 1,
		})
	}
	b := testBuilder()
	b.MaxEdges = 3
	g, err := b.Build(context.Background(), store, Query{}, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Edges) != 3 || !g.Meta.Truncated {
		t.Fatalf("truncation not applied: %d edges, truncated=%v", len(g.Edges), g.Meta.Truncated)
	}
	if g.Edges[0].Bytes != 10 {
		t.Errorf("the largest edge must survive, got %d", g.Edges[0].Bytes)
	}
	for _, n := range g.Nodes {
		if n.ID == "grp:a" {
			t.Error("a node without any remaining edge was not removed")
		}
	}
}

// TestClustersBySite wraps the internal networks into bubbles per site; the
// internet stays on the outer ring and is never clustered.
func TestClustersBySite(t *testing.T) {
	grp := func(n string) NodeKey { return NodeKey{Kind: KindGroup, Group: n} }
	store := &fakeStore{
		groups: []GroupInfo{
			{Name: "Server-DC", Devices: 6, Private: true, Site: "HQ", Role: "servers"},
			{Name: "Clients-Office", Devices: 20, Private: true, Site: "HQ", Role: "clients"},
			{Name: "IoT", Devices: 9, Private: true, Site: "Workshop", Role: "iot"},
			{Name: "Cams", Devices: 4, Private: true, Site: "Workshop", Role: "iot"},
			{Name: "203.0.113.0/24", Devices: 4, Auto: true},
		},
		aggs: []Agg{
			{Src: grp("Clients-Office"), Dst: grp("Server-DC"), Port: 445, Bytes: 90, Flows: 2},
			{Src: grp("IoT"), Dst: grp("Server-DC"), Port: 445, Bytes: 80, Flows: 2},
			{Src: grp("Cams"), Dst: grp("IoT"), Port: 554, Bytes: 60, Flows: 2},
			{Src: grp("Server-DC"), Dst: grp("203.0.113.0/24"), Port: 53, Bytes: 70, Flows: 2},
		},
	}

	// Opened: sites start collapsed (see TestCollapsedBubbles).
	open := Query{Toggled: map[string]bool{"cluster:|site:HQ": true, "cluster:|site:Workshop": true}}
	g, err := testBuilder().Build(context.Background(), store, open, RingsScope, ClusterSite)
	if err != nil {
		t.Fatal(err)
	}

	// Default: both sites collapsed, their edges moved onto them.
	shut, err := testBuilder().Build(context.Background(), store, Query{}, RingsScope, ClusterSite)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]Node{}
	for _, n := range shut.Nodes {
		ids[n.ID] = n
	}
	if n := ids["cluster:|site:HQ"]; !n.Collapsed || n.Devices == 0 {
		t.Errorf("HQ should be collapsed: %+v", n)
	}
	if _, ok := ids["grp:Server-DC"]; ok {
		t.Error("a network of a collapsed site is still drawn")
	}
	edges := map[string]uint64{}
	for _, e := range shut.Edges {
		edges[e.ID] = e.Bytes
	}
	want := map[string]uint64{
		"cluster:|site:Workshop->cluster:|site:HQ": 80,
		"cluster:|site:HQ->grp:203.0.113.0/24":     70,
	}
	if len(edges) != len(want) {
		t.Errorf("edges %v, want %v", edges, want)
	}
	for id, b := range want {
		if edges[id] != b {
			t.Errorf("edge %s: %d bytes, want %d (all: %v)", id, edges[id], b, edges)
		}
	}

	byID := map[string]Node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}

	hq := byID["cluster:|site:HQ"]
	if hq.Kind != KindCluster || hq.Label != "HQ" {
		t.Fatalf("HQ bubble missing: %+v", hq)
	}
	if byID["grp:Server-DC"].Parent != hq.ID || byID["grp:Clients-Office"].Parent != hq.ID {
		t.Error("the HQ networks are not inside the HQ bubble")
	}
	if byID["grp:IoT"].Parent != "cluster:|site:Workshop" {
		t.Errorf("IoT sits in %q", byID["grp:IoT"].Parent)
	}
	// The bubble carries the sum of its members.
	if hq.BytesIn+hq.BytesOut == 0 {
		t.Error("the bubble carries no figures")
	}
	// External networks are never clustered - they belong on the outer ring.
	if byID["grp:203.0.113.0/24"].Parent != "" {
		t.Errorf("external network was clustered: %+v", byID["grp:203.0.113.0/24"])
	}
	// Rings stay at two: internal and internet.
	if len(g.Meta.Rings) != 2 {
		t.Fatalf("want 2 rings, got %+v", g.Meta.Rings)
	}
	if g.Meta.Rings[1].Name != InternetRing {
		t.Errorf("the internet must be outermost: %+v", g.Meta.Rings)
	}
	// Only top-level nodes get a ring; nodes inside a bubble do not.
	if byID["grp:Server-DC"].Ring != "" {
		t.Errorf("a clustered node must not carry a ring: %q", byID["grp:Server-DC"].Ring)
	}
	if hq.Ring != InternalRing {
		t.Errorf("the bubble belongs on the internal ring, got %q", hq.Ring)
	}
}

// TestClusterSiteRole nests roles inside sites, and drops bubbles that would
// hold a single network.
func TestClusterSiteRole(t *testing.T) {
	grp := func(n string) NodeKey { return NodeKey{Kind: KindGroup, Group: n} }
	store := &fakeStore{
		groups: []GroupInfo{
			{Name: "Server-DC", Devices: 6, Private: true, Site: "HQ", Role: "servers"},
			{Name: "Server-DR", Devices: 3, Private: true, Site: "HQ", Role: "servers"},
			{Name: "Clients-Office", Devices: 20, Private: true, Site: "HQ", Role: "clients"},
			{Name: "NoAttrs", Devices: 2, Private: true},
		},
		aggs: []Agg{
			{Src: grp("Clients-Office"), Dst: grp("Server-DC"), Port: 445, Bytes: 90, Flows: 2},
			{Src: grp("Server-DR"), Dst: grp("Server-DC"), Port: 445, Bytes: 50, Flows: 2},
			{Src: grp("NoAttrs"), Dst: grp("Server-DC"), Port: 445, Bytes: 10, Flows: 1},
		},
	}
	g, err := testBuilder().Build(context.Background(), store, Query{Toggled: map[string]bool{"cluster:|site:HQ": true}}, RingsScope, ClusterSiteRole)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}

	site := "cluster:|site:HQ"
	role := "cluster:|site:HQ|role:servers"
	if byID[role].Parent != site {
		t.Errorf("the role bubble is not inside the site bubble: %+v", byID[role])
	}
	if byID["grp:Server-DC"].Parent != role || byID["grp:Server-DR"].Parent != role {
		t.Error("both server networks belong in the servers bubble")
	}
	// clients has a single member, so that bubble is dropped and the network
	// hangs directly in the site.
	if _, ok := byID["cluster:|site:HQ|role:clients"]; ok {
		t.Error("a bubble around one network must be dropped")
	}
	if byID["grp:Clients-Office"].Parent != site {
		t.Errorf("Clients-Office should hang in the site, is in %q", byID["grp:Clients-Office"].Parent)
	}
	// Without attributes a network stays loose on the ring.
	if byID["grp:NoAttrs"].Parent != "" {
		t.Errorf("a network without attributes must not be clustered: %+v", byID["grp:NoAttrs"])
	}
}

// TestClusterNone leaves everything flat.
func TestClusterNone(t *testing.T) {
	store := &fakeStore{
		groups: []GroupInfo{
			{Name: "A", Devices: 4, Private: true, Site: "HQ"},
			{Name: "B", Devices: 4, Private: true, Site: "HQ"},
		},
		aggs: []Agg{{
			Src: NodeKey{Kind: KindGroup, Group: "A"}, Dst: NodeKey{Kind: KindGroup, Group: "B"},
			Port: 443, Bytes: 10, Flows: 1,
		}},
	}
	g, err := testBuilder().Build(context.Background(), store, Query{}, RingsScope, ClusterNone)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range g.Nodes {
		if n.Kind == KindCluster || n.Parent != "" {
			t.Errorf("cluster=none must stay flat: %+v", n)
		}
	}
}

// A provider with one address keeps its name; a private group and a bare /24
// with one device are drawn as that device.
func TestProviderIsNeverSolo(t *testing.T) {
	_, solo, _, err := Builder{}.resolve(context.Background(), nil, Query{}, []GroupInfo{
		{Name: "Example Transit (AS64500)", Devices: 1},
		{Name: "Clients", Devices: 1, Private: true},
		{Name: "203.0.113.0/24", Devices: 1, Auto: true},
	})
	if err != nil || len(solo) != 2 || solo["Example Transit (AS64500)"] {
		t.Errorf("solo %v, %v", solo, err)
	}
}

// The limits count what is drawn, and the smallest go first.
func TestLimit(t *testing.T) {
	nodes := []Node{{ID: "site"}, {ID: "a", Parent: "site"}, {ID: "b"}, {ID: "c"}, {ID: "z"}}
	edges := []Edge{{Source: "a", Target: "b", Bytes: 1}, {Source: "a", Target: "c", Bytes: 5}, {Source: "a", Target: "z", Bytes: 9}}
	ids := func(b Builder) string {
		n, e, cut := b.limit(nodes, append([]Edge(nil), edges...))
		out := fmt.Sprintf("%v %d", cut, len(e))
		for _, x := range n {
			out += " " + x.ID
		}
		return out
	}
	for want, b := range map[string]Builder{
		"false 3 site a b c z": {MaxNodes: 5, MaxEdges: 3},
		"true 2 site a c z":    {MaxNodes: 3},
		"true 1 site a z":      {MaxEdges: 1},
	} {
		if got := ids(b); got != want {
			t.Errorf("%d nodes, %d edges: %q, want %q", b.MaxNodes, b.MaxEdges, got, want)
		}
	}
}
