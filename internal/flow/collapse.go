package flow

import "sort"

// bubbleCollapsed tells whether a site/role bubble is drawn as one node.
// Outermost bubbles start collapsed, so the first view shows sites, not
// every network; inner ones open. A search or filter opens all, since the
// hits are what one wants to see. q.Toggled flips the default.
func bubbleCollapsed(n Node, q Query) bool {
	def := n.Parent == "" && q.Search == "" && q.Filter == nil
	return def != q.Toggled[n.ID]
}

// collapseClusters folds collapsed bubbles: their members disappear, and
// their edges are moved to the bubble and merged as for a collapsed group
// (bytes, packets, flows, services and paths summed). A bubble with an
// expanded group inside stays open unless the user closed it.
func collapseClusters(nodes []Node, edges []Edge, q Query, b Builder) ([]Node, []Edge) {
	byID := make(map[string]*Node, len(nodes))
	for i := range nodes {
		byID[nodes[i].ID] = &nodes[i]
	}
	hasOpenGroup := map[string]bool{}
	for _, n := range nodes {
		if n.Kind == KindGroup && n.Expanded {
			for p := n.Parent; p != ""; p = byID[p].Parent {
				hasOpenGroup[p] = true
				if byID[p] == nil {
					break
				}
			}
		}
	}
	collapsed := map[string]bool{}
	for _, n := range nodes {
		if n.Kind != KindCluster || !bubbleCollapsed(n, q) {
			continue
		}
		if hasOpenGroup[n.ID] && !q.Toggled[n.ID] {
			continue
		}
		collapsed[n.ID] = true
	}
	if len(collapsed) == 0 {
		return nodes, edges
	}

	// rep is the outermost collapsed bubble around a node, or the node.
	rep := func(id string) string {
		out := id
		for p := byID[id]; p != nil && p.Parent != ""; p = byID[p.Parent] {
			if collapsed[p.Parent] {
				out = p.Parent
			}
		}
		return out
	}

	keep := make([]Node, 0, len(nodes))
	devices := map[string]int{}
	for _, n := range nodes {
		r := rep(n.ID)
		if r != n.ID {
			if n.Kind == KindGroup {
				devices[r] += n.Devices
			}
			continue
		}
		keep = append(keep, n)
	}
	for i := range keep {
		if collapsed[keep[i].ID] {
			keep[i].Collapsed = true
			keep[i].Devices = devices[keep[i].ID]
		}
	}

	merged := map[string]*Edge{}
	var order []string
	peers := map[string]map[string]struct{}{}
	for _, e := range edges {
		src, dst := rep(e.Source), rep(e.Target)
		if src == dst {
			continue // inside one collapsed bubble
		}
		if src == e.Source && dst == e.Target {
			ec := e
			merged[e.ID] = &ec
			order = append(order, e.ID)
			continue
		}
		id := src + "->" + dst
		m, ok := merged[id]
		if !ok {
			m = &Edge{ID: id, Source: src, Target: dst}
			merged[id] = m
			order = append(order, id)
		}
		m.Bytes += e.Bytes
		m.Packets += e.Packets
		m.Flows += e.Flows
		for _, s := range e.Services {
			m.addService(Agg{Port: s.Port, Proto: s.Proto, Service: s.Name, Bytes: s.Bytes, Packets: s.Packets, Flows: s.Flows})
		}
		for p, n := range e.Paths {
			if m.Paths == nil {
				m.Paths = map[string]uint64{}
			}
			m.Paths[p] += n
		}
		addPeer(peers, src, dst)
		addPeer(peers, dst, src)
	}
	out := make([]Edge, 0, len(merged))
	for _, id := range order {
		e := merged[id]
		if collapsed[e.Source] || collapsed[e.Target] {
			e.Label, e.Path = "", ""
			e.finish()
		}
		out = append(out, *e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	for i := range keep {
		if collapsed[keep[i].ID] {
			keep[i].Peers = len(peers[keep[i].ID])
		}
	}
	return keep, out
}
