package flow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// Roles assigned by the heuristic.
const (
	RoleServer = "server"
	RoleClient = "client"
)

// Scopes: private address space versus everything else.
const (
	ScopeInternal = "internal"
	ScopeExternal = "external"
)

// Ring grouping modes. The rings are the outer structure: private address
// space inside, the internet outside.
const (
	RingsScope = "scope"
	RingsOff   = "off"
)

// Cluster modes. Clusters are bubbles *inside* the internal ring, one per
// network site and/or role - not further rings.
const (
	ClusterNone     = "none"
	ClusterSite     = "site"
	ClusterRole     = "role"
	ClusterSiteRole = "site-role"
)

// MinClusterMembers: a bubble around a single network is noise, so clusters
// below this are dropped and their members move up a level.
const MinClusterMembers = 2

// Ring names. Internet always sits outermost.
const (
	InternalRing = "Internal"
	InternetRing = "Internet"
)

func scopeOf(private bool) string {
	if private {
		return ScopeInternal
	}
	return ScopeExternal
}

// Node is a node in the graph we hand out. Group nodes are either collapsed
// (a node of their own) or expanded (a Cytoscape compound holding the devices
// as children).
type Node struct {
	ID       string   `json:"id"`
	Kind     NodeKind `json:"kind"`
	Label    string   `json:"label"`
	Group    string   `json:"group"`
	Addr     string   `json:"addr,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	Expanded bool     `json:"expanded,omitempty"`
	// Collapsed: a site/role bubble drawn as one node with its members'
	// edges (see collapseClusters).
	Collapsed bool `json:"collapsed,omitempty"`
	Auto      bool `json:"auto,omitempty"`
	// Solo: the only active device of its group - drawn without a hull,
	// because a group with one member is not a group.
	Solo bool `json:"solo,omitempty"`
	// Scope is "internal" (RFC 1918) or "external".
	Scope string `json:"scope"`
	// Ring is the ring this node belongs to, empty when rings are off.
	Ring string `json:"ring,omitempty"`
	// ClusterKind is "site" or "role" on a cluster node, empty otherwise.
	ClusterKind string `json:"clusterKind,omitempty"`
	// NetRole and Site are the attributes of the node's network.
	NetRole  string   `json:"netRole,omitempty"`
	Site     string   `json:"site,omitempty"`
	Devices  int      `json:"devices,omitempty"`
	Role     string   `json:"role,omitempty"`
	Ports    []string `json:"ports,omitempty"` // services this node offers
	BytesIn  uint64   `json:"bytesIn"`
	BytesOut uint64   `json:"bytesOut"`
	Peers    int      `json:"peers"`
}

// EdgeService is one service's share of an edge.
type EdgeService struct {
	Port    uint16 `json:"port"`
	Name    string `json:"name"`
	Proto   string `json:"proto,omitempty"`
	Bytes   uint64 `json:"bytes"`
	Packets uint64 `json:"packets"`
	Flows   uint64 `json:"flows"`
}

// Edge is a directed edge between two nodes, summed over all ports.
type Edge struct {
	ID       string        `json:"id"`
	Source   string        `json:"source"`
	Target   string        `json:"target"`
	Label    string        `json:"label"`
	Bytes    uint64        `json:"bytes"`
	Packets  uint64        `json:"packets"`
	Flows    uint64        `json:"flows"`
	Services []EdgeService `json:"services"`
	// Path is the way most of the edge's bytes take (local, routed,
	// firewall, internet); Paths breaks the bytes down by path. Both stay empty when
	// the store does not know where networks terminate.
	Path  string            `json:"path,omitempty"`
	Paths map[string]uint64 `json:"paths,omitempty"`
}

// RingInfo describes one ring, from the inside out.
type RingInfo struct {
	Name     string `json:"name"`
	Order    int    `json:"order"`
	Internal bool   `json:"internal"`
	Nodes    int    `json:"nodes"`
}

// Meta describes what the query returned.
type Meta struct {
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Generated time.Time `json:"generated"`
	Nodes     int       `json:"nodes"`
	Edges     int       `json:"edges"`
	// Rows is the number of rows in a flow table response.
	Rows       int        `json:"rows,omitempty"`
	TotalBytes uint64     `json:"totalBytes"`
	Expanded   []string   `json:"expanded"`
	Groups     []string   `json:"groups"`
	Expandable []string   `json:"expandable"`
	Rings      []RingInfo `json:"rings,omitempty"`
	Truncated  bool       `json:"truncated"`
	// Sampled > 1 means the window was read as a sample and scaled up. Demo
	// store only.
	Sampled     int   `json:"sampled"`
	QueryMillis int64 `json:"queryMillis"`
}

// Graph is the response of /api/graph.
type Graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	Meta  Meta   `json:"meta"`
}

// Builder assembles the graph from the store's results: nodes, edges, service
// names, roles and rings.
type Builder struct {
	Services     map[int]string
	RoleMinPeers int
	RoleMaxPort  int
	MaxEdges     int
	MaxNodes     int
	// Rings is the default ring mode; a query may override it.
	Rings string
	// Clusters is the default cluster mode; a query may override it.
	Clusters string
}

// knownService reports whether a port appears in the service table.
func (b Builder) knownService(port uint16) bool {
	_, ok := b.Services[int(port)]
	return ok
}

// Build queries the store and assembles the graph. Rings selects the ring
// mode; an empty value falls back to the builder's default.
func (b Builder) Build(ctx context.Context, store Store, q Query, rings, cluster string) (*Graph, error) {
	started := time.Now()
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if rings == "" {
		rings = b.Rings
	}
	if cluster == "" {
		cluster = b.Clusters
	}

	groups, err := store.Groups(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("loading groups: %w", err)
	}

	eff, solo, opened, err := b.resolve(ctx, store, q, groups)
	if err != nil {
		return nil, err
	}

	aggs, err := store.Aggregate(ctx, eff)
	if err != nil {
		return nil, fmt.Errorf("loading edges: %w", err)
	}

	g := &Graph{Meta: Meta{From: q.From, To: q.To, Generated: started}}
	nodes := newNodeSet()
	info := make(map[string]GroupInfo, len(groups))

	// Create group nodes even when the filter left them without an edge -
	// otherwise a group disappears while you are still typing. Groups with
	// exactly one active device get no node: the device stands in for them.
	for _, gi := range groups {
		info[gi.Name] = gi
		g.Meta.Groups = append(g.Meta.Groups, gi.Name)
		if solo[gi.Name] {
			continue
		}
		g.Meta.Expandable = append(g.Meta.Expandable, gi.Name)

		n := nodes.ensure(NodeKey{Kind: KindGroup, Group: gi.Name})
		n.Label = gi.Name
		n.Devices = gi.Devices
		n.Auto = gi.Auto
		n.NetRole = gi.Role
		n.Site = gi.Site
		n.Scope = scopeOf(gi.Private)
		n.Expanded = eff.IsExpanded(gi.Name)
	}

	// Add the devices of expanded groups so quiet devices show up inside the
	// compound as well.
	devices, err := store.Devices(ctx, eff, expandedGroups(eff, groups))
	if err != nil {
		return nil, fmt.Errorf("loading devices: %w", err)
	}
	for _, d := range devices {
		n := nodes.ensure(NodeKey{Kind: KindDevice, Group: d.Group, Addr: d.Addr})
		n.Label = d.Addr
		if d.Name != "" {
			n.Label = d.Name
		}
		n.Parent = "grp:" + d.Group
	}

	edges := map[string]*Edge{}
	peers := map[string]map[string]struct{}{}

	for _, a := range aggs {
		src := nodes.ensure(a.Src)
		dst := nodes.ensure(a.Dst)
		if src.ID == dst.ID {
			continue // traffic inside one collapsed group
		}

		src.BytesOut += a.Bytes
		dst.BytesIn += a.Bytes
		g.Meta.TotalBytes += a.Bytes

		addPeer(peers, src.ID, dst.ID)
		addPeer(peers, dst.ID, src.ID)

		id := src.ID + "->" + dst.ID
		e, ok := edges[id]
		if !ok {
			e = &Edge{ID: id, Source: src.ID, Target: dst.ID}
			edges[id] = e
		}
		e.Bytes += a.Bytes
		e.Packets += a.Packets
		e.Flows += a.Flows
		e.addService(a)
		if a.Path != "" {
			if e.Paths == nil {
				e.Paths = map[string]uint64{}
			}
			e.Paths[a.Path] += a.Bytes
		}
	}

	for id, set := range peers {
		if n := nodes.byID[id]; n != nil {
			n.Peers = len(set)
		}
	}

	if len(eff.Expanded) > 0 {
		counts, err := store.ServicePeers(ctx, eff)
		if err != nil {
			return nil, fmt.Errorf("determining roles: %w", err)
		}
		b.assignRoles(nodes, counts)
	}

	finishDevices(nodes, solo, info)

	g.Edges = make([]Edge, 0, len(edges))
	for _, e := range edges {
		e.finish()
		g.Edges = append(g.Edges, *e)
	}
	sort.Slice(g.Edges, func(i, j int) bool {
		if g.Edges[i].Bytes != g.Edges[j].Bytes {
			return g.Edges[i].Bytes > g.Edges[j].Bytes
		}
		return g.Edges[i].ID < g.Edges[j].ID
	})

	rollUpChildren(nodes)

	g.Nodes = nodes.sorted()
	g.Nodes = keepReferenced(g.Nodes, g.Edges)
	g.Nodes = applyClusters(g.Nodes, cluster)
	g.Nodes, g.Edges = collapseClusters(g.Nodes, g.Edges, q, b)
	g.Nodes, g.Edges, g.Meta.Truncated = b.limit(g.Nodes, g.Edges)
	g.Meta.Rings = assignRings(g.Nodes, rings)
	sort.Strings(g.Meta.Groups)
	sort.Strings(g.Meta.Expandable)
	g.Meta.Nodes = len(g.Nodes)
	g.Meta.Edges = len(g.Edges)
	g.Meta.Expanded = sortedKeys(opened)
	g.Meta.Sampled = sampleFactor(store, eff)
	g.Meta.QueryMillis = time.Since(started).Milliseconds()
	return g, nil
}

// assignRings labels every top-level node with its ring and returns the rings
// ordered from the inside out. Internet is always outermost.
func assignRings(nodes []Node, mode string) []RingInfo {
	if mode == RingsOff || mode == "" {
		return nil
	}
	count := map[string]int{}
	internal := map[string]bool{}

	for i := range nodes {
		n := &nodes[i]
		if n.Parent != "" {
			continue // children follow their compound
		}
		name := InternetRing
		if n.Scope == ScopeInternal {
			name = InternalRing
			internal[name] = true
		}
		n.Ring = name
		count[name]++
	}

	out := make([]RingInfo, 0, len(count))
	for name, nodes := range count {
		out = append(out, RingInfo{Name: name, Internal: internal[name], Nodes: nodes})
	}
	// Inner rings alphabetically for a stable picture across refreshes,
	// Internet last.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Internal != out[j].Internal {
			return out[i].Internal
		}
		return out[i].Name < out[j].Name
	})
	for i := range out {
		out[i].Order = i
	}
	return out
}

// clusterChain returns the bubble labels a node belongs to, outermost first.
func clusterChain(n Node, mode string) []clusterStep {
	var out []clusterStep
	add := func(kind, value string) {
		if value != "" {
			out = append(out, clusterStep{Kind: kind, Value: value})
		}
	}
	switch mode {
	case ClusterSite:
		add("site", n.Site)
	case ClusterRole:
		add("role", n.NetRole)
	case ClusterSiteRole:
		add("site", n.Site)
		add("role", n.NetRole)
	}
	return out
}

type clusterStep struct{ Kind, Value string }

type clusterNode struct {
	ID     string
	Parent string
	Label  string
	Kind   string
}

// applyClusters wraps the top-level internal nodes into synthetic bubbles by
// site and/or role. The bubbles sit *inside* the internal ring - they are not
// further rings. Nodes without the attribute stay loose, and a bubble around a
// single network is dropped again: one member is not a group.
func applyClusters(nodes []Node, mode string) []Node {
	if mode == "" || mode == ClusterNone {
		return nodes
	}

	clusters := map[string]*clusterNode{}
	parentOf := map[string]string{}

	for _, n := range nodes {
		if n.Parent != "" || n.Scope != ScopeInternal {
			continue
		}
		parent := ""
		for _, step := range clusterChain(n, mode) {
			id := parent + "|" + step.Kind + ":" + step.Value
			if _, ok := clusters[id]; !ok {
				clusters[id] = &clusterNode{ID: id, Parent: parent, Label: step.Value, Kind: step.Kind}
			}
			parent = id
		}
		if parent != "" {
			parentOf[n.ID] = parent
		}
	}

	pruneClusters(clusters, parentOf)
	if len(clusters) == 0 {
		return nodes
	}

	// Hand the parents to the nodes and sum their figures upwards.
	byID := make(map[string]*Node, len(nodes))
	for i := range nodes {
		byID[nodes[i].ID] = &nodes[i]
	}
	totals := map[string][2]uint64{}
	for id, parent := range parentOf {
		n := byID[id]
		if n == nil {
			continue
		}
		n.Parent = parent
		for p := parent; p != ""; p = clusters[p].Parent {
			t := totals[p]
			totals[p] = [2]uint64{t[0] + n.BytesIn, t[1] + n.BytesOut}
			if clusters[p].Parent == "" {
				break
			}
		}
	}

	out := make([]Node, 0, len(nodes)+len(clusters))
	ids := make([]string, 0, len(clusters))
	for id := range clusters {
		ids = append(ids, id)
	}
	// Shallow bubbles first: Cytoscape needs a parent before its child.
	sort.Slice(ids, func(i, j int) bool {
		di, dj := strings.Count(ids[i], "|"), strings.Count(ids[j], "|")
		if di != dj {
			return di < dj
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		c := clusters[id]
		node := Node{
			ID:          "cluster:" + c.ID,
			Kind:        KindCluster,
			ClusterKind: c.Kind,
			Label:       c.Label,
			Group:       c.Label,
			Scope:       ScopeInternal,
			BytesIn:     totals[id][0],
			BytesOut:    totals[id][1],
		}
		if c.Parent != "" {
			node.Parent = "cluster:" + c.Parent
		}
		if c.Kind == "site" {
			node.Site = c.Label
		} else {
			node.NetRole = c.Label
		}
		out = append(out, node)
	}
	for _, n := range nodes {
		if p, ok := parentOf[n.ID]; ok && p != "" {
			n.Parent = "cluster:" + p
		}
		out = append(out, n)
	}
	return out
}

// pruneClusters removes bubbles with too few members and lifts their contents
// one level up. Dissolving one bubble can leave its parent underfull, so this
// runs until nothing changes.
func pruneClusters(clusters map[string]*clusterNode, parentOf map[string]string) {
	for {
		children := map[string]int{}
		for _, p := range parentOf {
			children[p]++
		}
		for _, c := range clusters {
			if c.Parent != "" {
				children[c.Parent]++
			}
		}

		dropped := false
		for id, c := range clusters {
			if children[id] >= MinClusterMembers {
				continue
			}
			for node, p := range parentOf {
				if p == id {
					parentOf[node] = c.Parent
				}
			}
			for _, other := range clusters {
				if other.Parent == id {
					other.Parent = c.Parent
				}
			}
			delete(clusters, id)
			dropped = true
		}
		if !dropped {
			return
		}
	}
}

// resolve decides which groups actually get resolved to device level: the ones
// the client expanded, the ones with exactly one active device, and the ones
// where the search hits a device.
//
// It returns the adjusted query, the solo groups, and the groups the UI should
// show as expanded (solo groups are not among them - they are no longer
// groups).
func (b Builder) resolve(ctx context.Context, store Store, q Query, groups []GroupInfo) (Query, map[string]bool, map[string]bool, error) {
	eff := q
	eff.Expanded = make(map[string]bool, len(q.Expanded)+len(groups))
	opened := make(map[string]bool, len(q.Expanded))
	for name, open := range q.Expanded {
		eff.Expanded[name] = open
		opened[name] = open
	}

	if q.Search != "" {
		hits, err := store.GroupsWithDevice(ctx, q)
		if err != nil {
			return eff, nil, nil, fmt.Errorf("resolving search hits: %w", err)
		}
		for _, name := range hits {
			eff.Expanded[name] = true
			opened[name] = true
		}
	}

	solo := map[string]bool{}
	for _, gi := range groups {
		// A provider keeps its name also with one address: the address alone
		// would not tell whose it is.
		if gi.Devices == 1 && (gi.Private || gi.Auto) {
			solo[gi.Name] = true
			eff.Expanded[gi.Name] = true
			delete(opened, gi.Name)
		}
	}
	return eff, solo, opened, nil
}

// expandedGroups returns the names of the groups resolved to device level.
func expandedGroups(q Query, groups []GroupInfo) map[string]bool {
	out := make(map[string]bool, len(groups))
	for _, gi := range groups {
		if q.IsExpanded(gi.Name) {
			out[gi.Name] = true
		}
	}
	return out
}

// finishDevices frees solo devices from their hull and copies the network
// attributes down from the group.
func finishDevices(nodes *nodeSet, solo map[string]bool, info map[string]GroupInfo) {
	for _, n := range nodes.byID {
		if n.Kind != KindDevice {
			continue
		}
		n.Scope = scopeOf(IsInternal(n.Addr))
		if gi, ok := info[n.Group]; ok {
			n.NetRole = gi.Role
			n.Site = gi.Site
		}
		if solo[n.Group] {
			n.Solo = true
			n.Parent = ""
		}
	}
}

// assignRoles marks server or client based on the number of distinct peers on
// a fixed port.
func (b Builder) assignRoles(nodes *nodeSet, counts []PeerCount) {
	minPeers := b.RoleMinPeers
	if minPeers <= 0 {
		minPeers = 3
	}
	served := map[string]map[string]struct{}{}
	for _, c := range counts {
		if c.Peers < minPeers {
			continue
		}
		if int(c.Port) > b.RoleMaxPort && !c.Named && !b.knownService(c.Port) {
			continue
		}
		id := NodeKey{Kind: KindDevice, Addr: c.Addr}.ID()
		set, ok := served[id]
		if !ok {
			set = map[string]struct{}{}
			served[id] = set
		}
		set[c.Service] = struct{}{}
	}
	for _, n := range nodes.byID {
		if n.Kind != KindDevice {
			continue
		}
		n.Role = RoleClient
		set := served[n.ID]
		if len(set) == 0 {
			continue
		}
		ports := make([]string, 0, len(set))
		for name := range set {
			ports = append(ports, name)
		}
		sort.Strings(ports)
		n.Role = RoleServer
		n.Ports = ports
	}
}

// addService books an aggregate row onto the matching service slot of an edge.
func (e *Edge) addService(a Agg) {
	for i := range e.Services {
		if e.Services[i].Port == a.Port && e.Services[i].Proto == a.Proto && e.Services[i].Name == a.Service {
			e.Services[i].Bytes += a.Bytes
			e.Services[i].Packets += a.Packets
			e.Services[i].Flows += a.Flows
			return
		}
	}
	e.Services = append(e.Services, EdgeService{
		Port:    a.Port,
		Name:    a.Service,
		Proto:   a.Proto,
		Bytes:   a.Bytes,
		Packets: a.Packets,
		Flows:   a.Flows,
	})
}

// finish sorts the services by volume and labels the edge with the largest.
func (e *Edge) finish() {
	var top uint64
	for p, n := range e.Paths {
		if e.Path == "" || n > top || (n == top && p < e.Path) {
			e.Path, top = p, n
		}
	}
	sort.Slice(e.Services, func(i, j int) bool {
		if e.Services[i].Bytes != e.Services[j].Bytes {
			return e.Services[i].Bytes > e.Services[j].Bytes
		}
		return e.Services[i].Port < e.Services[j].Port
	})
	if len(e.Services) == 0 {
		return
	}
	e.Label = e.Services[0].Name
	names := map[string]bool{} // one service may answer on several ports
	for _, s := range e.Services {
		names[s.Name] = true
	}
	if len(names) > 1 {
		e.Label = fmt.Sprintf("%s +%d", e.Services[0].Name, len(names)-1)
	}
	if len(e.Services) > 8 {
		e.Services = e.Services[:8]
	}
}

// rollUpChildren sums the devices' figures onto their group node. An expanded
// group has no edges of its own - without this the detail panel would show 0.
func rollUpChildren(nodes *nodeSet) {
	for _, n := range nodes.byID {
		if n.Kind != KindDevice || n.Parent == "" {
			continue
		}
		parent := nodes.byID[n.Parent]
		if parent == nil {
			continue
		}
		parent.BytesIn += n.BytesIn
		parent.BytesOut += n.BytesOut
	}
}

// nodeSet collects nodes and keeps them unique.
type nodeSet struct {
	byID  map[string]*Node
	order []string
}

func newNodeSet() *nodeSet {
	return &nodeSet{byID: map[string]*Node{}}
}

func (s *nodeSet) ensure(k NodeKey) *Node {
	id := k.ID()
	if n, ok := s.byID[id]; ok {
		return n
	}
	n := &Node{ID: id, Kind: k.Kind, Group: k.Group, Addr: k.Addr, Label: k.Group}
	if k.Kind == KindDevice {
		n.Label = k.Addr
		n.Parent = k.GroupID()
	}
	s.byID[id] = n
	s.order = append(s.order, id)
	return n
}

// sorted returns the nodes in a stable order: groups first, then devices.
func (s *nodeSet) sorted() []Node {
	out := make([]Node, 0, len(s.byID))
	for _, id := range s.order {
		out = append(out, *s.byID[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Kind == KindGroup) != (out[j].Kind == KindGroup) {
			return out[i].Kind == KindGroup
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// limit cuts the graph as it is drawn to MaxEdges and MaxNodes; the smallest
// by bytes go first. Hulls around a remaining node stay.
func (b Builder) limit(nodes []Node, edges []Edge) ([]Node, []Edge, bool) {
	manyEdges := b.MaxEdges > 0 && len(edges) > b.MaxEdges
	manyNodes := b.MaxNodes > 0 && len(nodes) > b.MaxNodes
	if !manyEdges && !manyNodes {
		return nodes, edges, false
	}
	sort.SliceStable(edges, func(i, j int) bool { return edges[i].Bytes > edges[j].Bytes })
	if manyEdges {
		edges = edges[:b.MaxEdges]
	}
	if manyNodes {
		bytes := map[string]uint64{}
		for _, e := range edges {
			bytes[e.Source] += e.Bytes
			bytes[e.Target] += e.Bytes
		}
		ids := slices.Sorted(maps.Keys(bytes))
		sort.SliceStable(ids, func(i, j int) bool { return bytes[ids[i]] > bytes[ids[j]] })
		for _, id := range ids[min(b.MaxNodes, len(ids)):] {
			delete(bytes, id)
		}
		kept := make([]Edge, 0, len(edges))
		for _, e := range edges {
			_, src := bytes[e.Source]
			_, dst := bytes[e.Target]
			if src && dst {
				kept = append(kept, e)
			}
		}
		edges = kept
	}

	parent := make(map[string]string, len(nodes))
	for _, n := range nodes {
		parent[n.ID] = n.Parent
	}
	keep := map[string]bool{}
	for _, e := range edges {
		for _, id := range []string{e.Source, e.Target} {
			for ; id != "" && !keep[id]; id = parent[id] {
				keep[id] = true
			}
		}
	}
	out := make([]Node, 0, len(keep))
	for _, n := range nodes {
		if keep[n.ID] {
			out = append(out, n)
		}
	}
	return out, edges, true
}

// keepReferenced drops devices without an edge, and
// parent nodes that would end up empty.
func keepReferenced(nodes []Node, edges []Edge) []Node {
	used := map[string]struct{}{}
	for _, e := range edges {
		used[e.Source] = struct{}{}
		used[e.Target] = struct{}{}
	}
	children := map[string]int{}
	for _, n := range nodes {
		if n.Kind == KindDevice {
			if _, ok := used[n.ID]; ok {
				children[n.Parent]++
			}
		}
	}
	out := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		switch n.Kind {
		case KindDevice:
			if _, ok := used[n.ID]; !ok {
				continue
			}
		case KindGroup:
			// Groups without an edge and without visible children go away.
			if _, ok := used[n.ID]; !ok && children[n.ID] == 0 {
				continue
			}
		}
		out = append(out, n)
	}
	return out
}

func addPeer(m map[string]map[string]struct{}, id, peer string) {
	set, ok := m[id]
	if !ok {
		set = map[string]struct{}{}
		m[id] = set
	}
	set[peer] = struct{}{}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
