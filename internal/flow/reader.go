package flow

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/akvarelo/akvarelo/internal/filter"
)

// End is one side of a Record.
type End struct {
	Addr  string
	Group string // the bubble the address belongs to
	Auto  bool   // Group is the automatic /24 or /64
	Role  string
	Site  string
	AS    uint32
	// Provider stands in for the address when its group is opened, for groups
	// with too many addresses to draw. Empty in every other group.
	Provider string
}

// Record is one conversation, client to server on a server port, with both
// directions of the traffic summed up.
type Record struct {
	Src, Dst              End
	Port                  uint16
	Proto                 string
	Service               string // filled in by Reader, as is Named; see Agg
	Named                 bool
	Path                  string // see package netpath; "" when unknown
	Exporter              string
	Bytes, Packets, Flows uint64
	First, Last           time.Time
}

// Source is what a store has to provide itself; Reader makes the queries of
// Store out of it.
type Source interface {
	// Records walks the records of the query's window. It may use the
	// search and port to leave out records that cannot match, but need not:
	// Reader decides on every record.
	Records(ctx context.Context, q Query, fn func(Record)) error
	// DeviceName returns the name of a device, "" when it has none.
	DeviceName(addr string) string
	// DeviceService returns the name a user gave this port of the device.
	DeviceService(addr, proto string, port uint16) (string, bool)
	// Gateway returns where an address terminates (see package netpath).
	Gateway(addr string) string
}

// Reader implements the queries of Store and ConversationSource on a Source,
// in memory. Stores embed it.
type Reader struct {
	Source Source
	// Services is the service table: port to name.
	Services map[int]string
}

// ServiceName translates a port with the service table. Unknown ports keep
// their number.
func ServiceName(services map[int]string, port uint16, proto string) string {
	if name, ok := services[int(port)]; ok {
		return name
	}
	proto = strings.ToLower(proto)
	switch {
	case port == 0 && (proto == "tcp" || proto == "udp"):
		// tcp/udp on port 0 stands for "no end on a known or low port"
		return proto + "/high"
	case port == 0:
		return proto
	case proto == "":
		return strconv.Itoa(int(port))
	}
	return proto + "/" + strconv.Itoa(int(port))
}

// service names what the record's destination serves: the one place that
// decides it, for the graph, the tables, the filters and the diagrams.
func (rd Reader) service(r Record) (name string, named bool) {
	if n, ok := rd.Source.DeviceService(r.Dst.Addr, r.Proto, r.Port); ok {
		return n, true
	}
	return ServiceName(rd.Services, r.Port, r.Proto), false
}

// scan walks the records that pass the query's filters.
func (rd Reader) scan(ctx context.Context, q Query, fn func(Record)) error {
	if err := q.Validate(); err != nil {
		return err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	hit := func(e End) bool {
		return rd.endMatches(e, needle) || strings.Contains(strings.ToLower(e.Group), needle)
	}
	return rd.Source.Records(ctx, q, func(r Record) {
		if q.Port != 0 && r.Port != q.Port {
			return
		}
		r.Service, r.Named = rd.service(r)
		if q.Service != "" && !strings.EqualFold(r.Service, q.Service) {
			return
		}
		if !filter.Match(q.Filter, filterRow{r, rd}) {
			return
		}
		if needle != "" {
			src := q.Direction != DirDst && hit(r.Src)
			if !src && (q.Direction == DirSrc || !hit(r.Dst)) {
				return
			}
		}
		fn(r)
	})
}

// deviceMatches compares the search term (lower case) with address and name.
func (rd Reader) deviceMatches(addr, needle string) bool {
	return strings.Contains(strings.ToLower(addr), needle) ||
		strings.Contains(strings.ToLower(rd.Source.DeviceName(addr)), needle)
}

// endMatches is deviceMatches that also knows the provider of the address.
func (rd Reader) endMatches(e End, needle string) bool {
	return rd.deviceMatches(e.Addr, needle) || strings.Contains(strings.ToLower(e.Provider), needle)
}

// device is what an end is drawn as in an opened group: its address, or its
// provider unless the search asks for exactly this end.
func (rd Reader) device(e End, q Query) string {
	if e.Provider == "" || q.Addresses {
		return e.Addr
	}
	if needle := strings.ToLower(strings.TrimSpace(q.Search)); needle != "" && rd.endMatches(e, needle) {
		return e.Addr
	}
	return e.Provider
}

// filterRow exposes one record to the advanced filter.
type filterRow struct {
	Record
	rd Reader
}

func (f filterRow) FilterString(field string) string {
	switch field {
	case "Proto":
		return f.Proto
	case "Service":
		return f.Service
	case "Exporter":
		return f.Exporter
	case "Path":
		return f.Path
	}
	e := f.Src
	if strings.HasPrefix(field, "Dst") {
		e = f.Dst
	}
	switch strings.TrimPrefix(strings.TrimPrefix(field, "Src"), "Dst") {
	case "Addr":
		return e.Addr
	case "Name":
		return f.rd.Source.DeviceName(e.Addr)
	case "Group":
		return e.Group
	case "Site":
		return e.Site
	case "Role":
		return e.Role
	case "Scope":
		return scopeOf(IsInternal(e.Addr))
	case "Gw":
		return f.rd.Source.Gateway(e.Addr)
	}
	return ""
}

func (f filterRow) FilterNumber(field string) int64 {
	switch field {
	case "Port":
		return int64(f.Port)
	case "Bytes":
		return int64(f.Bytes)
	case "SrcAS":
		return int64(f.Src.AS)
	case "DstAS":
		return int64(f.Dst.AS)
	}
	return 0
}

// key resolves an end at the resolution the query asks for.
func (rd Reader) key(e End, q Query) NodeKey {
	if q.IsExpanded(e.Group) {
		return NodeKey{Kind: KindDevice, Group: e.Group, Addr: rd.device(e, q)}
	}
	return NodeKey{Kind: KindGroup, Group: e.Group}
}

// Aggregate returns the graph's edges at the resolution the query asks for,
// largest first.
func (rd Reader) Aggregate(ctx context.Context, q Query) ([]Agg, error) {
	type key struct {
		src, dst             string
		port                 uint16
		proto, service, path string
	}
	acc := map[key]*Agg{}
	err := rd.scan(ctx, q, func(r Record) {
		src, dst := rd.key(r.Src, q), rd.key(r.Dst, q)
		k := key{src.ID(), dst.ID(), r.Port, r.Proto, r.Service, r.Path}
		a, ok := acc[k]
		if !ok {
			a = &Agg{Src: src, Dst: dst, Port: r.Port, Proto: r.Proto, Service: r.Service, Named: r.Named, Path: r.Path}
			acc[k] = a
		}
		a.Bytes += r.Bytes
		a.Packets += r.Packets
		a.Flows += r.Flows
	})
	if err != nil {
		return nil, err
	}
	out := make([]Agg, 0, len(acc))
	for _, a := range acc {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Src.ID()+out[i].Dst.ID() < out[j].Src.ID()+out[j].Dst.ID()
	})
	return out, nil
}

// Groups returns every group active in the window, by name.
func (rd Reader) Groups(ctx context.Context, q Query) ([]GroupInfo, error) {
	type group struct {
		info  GroupInfo
		addrs map[string]struct{}
	}
	seen := map[string]*group{}
	note := func(e End) {
		g, ok := seen[e.Group]
		if !ok {
			g = &group{info: GroupInfo{Name: e.Group, Auto: e.Auto, Private: true}, addrs: map[string]struct{}{}}
			seen[e.Group] = g
		}
		if g.info.Role == "" {
			g.info.Role = e.Role
		}
		if g.info.Site == "" {
			g.info.Site = e.Site
		}
		if _, ok := g.addrs[e.Addr]; !ok {
			g.addrs[e.Addr] = struct{}{}
			// private when every address seen is private
			g.info.Private = g.info.Private && IsInternal(e.Addr)
		}
	}
	if err := rd.scan(ctx, q, func(r Record) {
		note(r.Src)
		note(r.Dst)
	}); err != nil {
		return nil, err
	}
	out := make([]GroupInfo, 0, len(seen))
	for _, g := range seen {
		g.info.Devices = len(g.addrs)
		out = append(out, g.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Devices returns the devices of the given groups seen in the window, by
// group and address.
func (rd Reader) Devices(ctx context.Context, q Query, groups map[string]bool) ([]DeviceInfo, error) {
	type key struct{ group, addr string }
	seen := map[key]map[string]struct{}{} // the addresses behind a provider, nil for a device
	note := func(e End) {
		if !groups[e.Group] {
			return
		}
		k := key{e.Group, rd.device(e, q)}
		addrs, ok := seen[k]
		if k.addr == e.Addr {
			if !ok {
				seen[k] = nil
			}
			return
		}
		if !ok {
			addrs = map[string]struct{}{}
			seen[k] = addrs
		}
		addrs[e.Addr] = struct{}{}
	}
	if err := rd.scan(ctx, q, func(r Record) {
		note(r.Src)
		note(r.Dst)
	}); err != nil {
		return nil, err
	}
	out := make([]DeviceInfo, 0, len(seen))
	for k, addrs := range seen {
		d := DeviceInfo{Addr: k.addr, Group: k.group, Addresses: len(addrs)}
		if addrs == nil {
			d.Name = rd.Source.DeviceName(k.addr)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Addr < out[j].Addr
	})
	return out, nil
}

// ServicePeers counts, per device of an expanded group and per port, the
// distinct clients: always at address level, also when the client is drawn
// inside a collapsed group.
func (rd Reader) ServicePeers(ctx context.Context, q Query) ([]PeerCount, error) {
	if len(q.Expanded) == 0 {
		return nil, nil
	}
	type key struct {
		addr  string
		port  uint16
		proto string
	}
	type service struct {
		name  string
		named bool
		peers map[string]struct{}
	}
	acc := map[key]*service{}
	if err := rd.scan(ctx, q, func(r Record) {
		if !q.IsExpanded(r.Dst.Group) {
			return
		}
		k := key{rd.device(r.Dst, q), r.Port, r.Proto}
		if acc[k] == nil {
			acc[k] = &service{r.Service, r.Named, map[string]struct{}{}}
		}
		acc[k].peers[r.Src.Addr] = struct{}{}
	}); err != nil {
		return nil, err
	}
	out := make([]PeerCount, 0, len(acc))
	for k, s := range acc {
		out = append(out, PeerCount{Addr: k.addr, Port: k.port, Proto: k.proto, Peers: len(s.peers), Service: s.name, Named: s.named})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Addr != out[j].Addr {
			return out[i].Addr < out[j].Addr
		}
		return out[i].Port < out[j].Port
	})
	return out, nil
}

// GroupsWithDevice returns the groups in which the search term matches a
// device by address or name, not merely the group name.
func (rd Reader) GroupsWithDevice(ctx context.Context, q Query) ([]string, error) {
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	if needle == "" {
		return nil, nil
	}
	// Either end counts: someone searching for dc01 wants its group open,
	// whatever the direction.
	q.Direction = DirAny
	seen := map[string]struct{}{}
	note := func(e End) {
		if rd.endMatches(e, needle) {
			seen[e.Group] = struct{}{}
		}
	}
	if err := rd.scan(ctx, q, func(r Record) {
		note(r.Src)
		note(r.Dst)
	}); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for g := range seen {
		out = append(out, g)
	}
	sort.Strings(out)
	return out, nil
}

// Conversations returns every device pair and server port of the window with
// first and last sighting, largest first.
func (rd Reader) Conversations(ctx context.Context, q Query) ([]Conversation, error) {
	type key struct {
		src, dst string
		port     uint16
		proto    string
	}
	acc := map[key]*Conversation{}
	if err := rd.scan(ctx, q, func(r Record) {
		k := key{r.Src.Addr, r.Dst.Addr, r.Port, r.Proto}
		c, ok := acc[k]
		if !ok {
			c = &Conversation{
				SrcAddr: r.Src.Addr, SrcName: rd.Source.DeviceName(r.Src.Addr), SrcGroup: r.Src.Group, SrcSite: r.Src.Site, SrcRole: r.Src.Role,
				DstAddr: r.Dst.Addr, DstName: rd.Source.DeviceName(r.Dst.Addr), DstGroup: r.Dst.Group, DstSite: r.Dst.Site, DstRole: r.Dst.Role,
				Port: r.Port, Proto: r.Proto, FirstSeen: r.First, LastSeen: r.Last,
			}
			acc[k] = c
		}
		c.Bytes += r.Bytes
		c.Flows += r.Flows
		if r.First.Before(c.FirstSeen) {
			c.FirstSeen = r.First
		}
		if r.Last.After(c.LastSeen) {
			c.LastSeen = r.Last
		}
	}); err != nil {
		return nil, err
	}
	out := make([]Conversation, 0, len(acc))
	for _, c := range acc {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].SrcAddr+out[i].DstAddr < out[j].SrcAddr+out[j].DstAddr
	})
	return out, nil
}
