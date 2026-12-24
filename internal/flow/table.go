package flow

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Resolutions of the flow table.
const (
	ByDevice = "device" // one row per address pair
	ByGroup  = "group"  // one row per group pair
	ByView   = "view"   // follows whatever the graph currently has expanded
)

// FlowRow is one row of the aggregated flow table.
type FlowRow struct {
	SrcAddr  string `json:"srcAddr"`
	SrcName  string `json:"srcName"`
	SrcGroup string `json:"srcGroup"`
	SrcSite  string `json:"srcSite"`
	SrcRole  string `json:"srcRole"`
	DstAddr  string `json:"dstAddr"`
	DstName  string `json:"dstName"`
	DstGroup string `json:"dstGroup"`
	DstSite  string `json:"dstSite"`
	DstRole  string `json:"dstRole"`
	Port     uint16 `json:"port"`
	Service  string `json:"service"`
	Named    bool   `json:"named,omitempty"` // the service was entered for this device
	Proto    string `json:"proto"`
	Path     string `json:"path,omitempty"` // see package netpath
	Bytes    uint64 `json:"bytes"`
	Packets  uint64 `json:"packets"`
	Flows    uint64 `json:"flows"`
}

// FlowTable is the response of /api/flows.
type FlowTable struct {
	Rows []FlowRow `json:"rows"`
	Meta Meta      `json:"meta"`
}

// Sampler is implemented by stores that read large time windows as a sample.
// The demo store does; ClickHouse aggregates in full and does not.
type Sampler interface {
	SampleFactor(q Query) int
}

// Table builds the aggregated flow table. Mode is ByDevice, ByGroup or ByView.
func (b Builder) Table(ctx context.Context, store Store, q Query, mode string, limit int) (*FlowTable, error) {
	started := time.Now()
	if err := q.Validate(); err != nil {
		return nil, err
	}

	groups, err := store.Groups(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("loading groups: %w", err)
	}
	info := make(map[string]GroupInfo, len(groups))
	for _, gi := range groups {
		info[gi.Name] = gi
	}

	eff := q
	switch mode {
	case ByGroup:
		eff.Expanded = map[string]bool{}
	case ByView:
		// leave it as the graph currently stands
	default: // ByDevice
		eff.Addresses = true
		eff.Expanded = make(map[string]bool, len(groups))
		for _, gi := range groups {
			eff.Expanded[gi.Name] = true
		}
	}

	aggs, err := store.Aggregate(ctx, eff)
	if err != nil {
		return nil, fmt.Errorf("loading flows: %w", err)
	}

	// Look up device names so the table can show dc01 instead of only
	// 192.0.2.10.
	names := map[string]string{}
	devices, err := store.Devices(ctx, eff, expandedGroups(eff, groups))
	if err != nil {
		return nil, fmt.Errorf("loading devices: %w", err)
	}
	for _, d := range devices {
		if d.Name != "" {
			names[d.Addr] = d.Name
		}
	}

	t := &FlowTable{Meta: Meta{From: q.From, To: q.To, Generated: started}}
	t.Rows = make([]FlowRow, 0, len(aggs))
	for _, a := range aggs {
		if a.Src.ID() == a.Dst.ID() {
			continue
		}
		t.Meta.TotalBytes += a.Bytes
		t.Rows = append(t.Rows, FlowRow{
			SrcAddr:  a.Src.Addr,
			SrcName:  names[a.Src.Addr],
			SrcGroup: a.Src.Group,
			SrcSite:  info[a.Src.Group].Site,
			SrcRole:  info[a.Src.Group].Role,
			DstAddr:  a.Dst.Addr,
			DstName:  names[a.Dst.Addr],
			DstGroup: a.Dst.Group,
			DstSite:  info[a.Dst.Group].Site,
			DstRole:  info[a.Dst.Group].Role,
			Port:     a.Port,
			Service:  a.Service,
			Named:    a.Named,
			Proto:    a.Proto,
			Path:     a.Path,
			Bytes:    a.Bytes,
			Packets:  a.Packets,
			Flows:    a.Flows,
		})
	}

	sort.Slice(t.Rows, func(i, j int) bool {
		if t.Rows[i].Bytes != t.Rows[j].Bytes {
			return t.Rows[i].Bytes > t.Rows[j].Bytes
		}
		return t.Rows[i].SrcAddr+t.Rows[i].DstAddr < t.Rows[j].SrcAddr+t.Rows[j].DstAddr
	})
	if limit > 0 && len(t.Rows) > limit {
		t.Rows = t.Rows[:limit]
		t.Meta.Truncated = true
	}

	t.Meta.Rows = len(t.Rows)
	t.Meta.Edges = len(t.Rows)
	t.Meta.Expanded = sortedKeys(eff.Expanded)
	for _, gi := range groups {
		t.Meta.Groups = append(t.Meta.Groups, gi.Name)
	}
	sort.Strings(t.Meta.Groups)
	t.Meta.Sampled = sampleFactor(store, eff)
	t.Meta.QueryMillis = time.Since(started).Milliseconds()
	return t, nil
}

// sampleFactor reports the scale-up factor when the store reads a sample.
func sampleFactor(store Store, q Query) int {
	s, ok := store.(Sampler)
	if !ok {
		return 1
	}
	return s.SampleFactor(q)
}
