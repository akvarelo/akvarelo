package demo

import (
	"context"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/akvarelo/akvarelo/internal/filter"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
)

// record is a single demo flow, the way Akvorado would store it in
// ClickHouse.
type record struct {
	TS      time.Time
	Src     string
	Dst     string
	Port    uint16
	Proto   string
	Bytes   uint64
	Packets uint64
}

// convo is a conversation template: who talks to whom, how often, on which
// port.
type convo struct {
	Name     string
	Src      []string
	Dst      []string
	Port     uint16
	Proto    string
	PerMin   float64
	MinBytes uint64
	MaxBytes uint64
}

// maxBuckets caps how many minute buckets a query actually generates.
// Larger windows are sampled and scaled up - much like a sampling rate in
// real NetFlow.
const maxBuckets = 720

// cacheLimit is the number of cached minute buckets (a bit over two days).
const cacheLimit = 3000

// Store generates demo flows deterministically per minute bucket. The same
// minute means the same data, but every new minute brings new flows - so the
// auto-refresh shows real movement instead of noise.
type Store struct {
	topo   *topology
	convos []convo
	seed   uint64
	// services resolves a port to a name so the advanced filter can say
	// Service = SMB instead of Port = 445.
	services map[int]string
	// Paths marks flows with the way they take; nil switches that off.
	Paths *netpath.Live
	// Dir holds names entered by users; they win over the demo names. Extra
	// addresses are not applied to demo data.
	Dir *flow.Directory

	mu     sync.Mutex
	cache  map[int64][]record
	recent []int64
}

// New builds the demo store with a fixed topology and fixed templates. The
// services table is the one from the configuration; nil is fine, the advanced
// filter then only knows port numbers.
func New(services map[int]string) *Store {
	topo, p := buildTopology()
	return &Store{
		topo:     topo,
		convos:   buildConvos(p),
		seed:     0x5f10_1a9e,
		services: services,
		cache:    map[int64][]record{},
	}
}

// filterRow exposes one record to the advanced filter.
type filterRow struct {
	rec   record
	store *Store
}

func (r filterRow) FilterString(field string) string {
	src := r.store.lookup(r.rec.Src)
	dst := r.store.lookup(r.rec.Dst)
	block := func(d device) netBlock {
		b, _ := r.store.topo.block(d.Group)
		return b
	}
	scope := func(addr string) string {
		if flow.IsInternal(addr) {
			return flow.ScopeInternal
		}
		return flow.ScopeExternal
	}
	switch field {
	case "SrcAddr":
		return src.Addr
	case "DstAddr":
		return dst.Addr
	case "SrcName":
		return src.Name
	case "DstName":
		return dst.Name
	case "SrcGroup":
		return src.Group
	case "DstGroup":
		return dst.Group
	case "SrcSite":
		return block(src).Site
	case "DstSite":
		return block(dst).Site
	case "SrcRole":
		return block(src).Role
	case "DstRole":
		return block(dst).Role
	case "SrcScope":
		return scope(src.Addr)
	case "DstScope":
		return scope(dst.Addr)
	case "Proto":
		return r.rec.Proto
	case "Path":
		return r.store.Paths.Path(r.rec.Src, r.rec.Dst)
	case "SrcGw":
		return r.store.Paths.Gateway(r.rec.Src)
	case "DstGw":
		return r.store.Paths.Gateway(r.rec.Dst)
	case "Service":
		if name, ok := r.store.services[int(r.rec.Port)]; ok {
			return name
		}
		return ""
	}
	return ""
}

func (r filterRow) FilterNumber(field string) int64 {
	switch field {
	case "Port":
		return int64(r.rec.Port)
	case "Bytes":
		return int64(r.rec.Bytes)
	}
	return 0
}

// buildConvos describes the everyday traffic of the demo network.
func buildConvos(p pools) []convo {
	return []convo{
		{"client DNS", p.allClients, p.dcs, 53, "udp", 70, 180, 900},
		{"kerberos", p.allClients, p.dcs, 88, "tcp", 14, 1200, 6000},
		{"LDAP", p.allClients, p.dcs, 389, "tcp", 11, 2000, 24000},
		{"GC-LDAP", p.office, p.dcs, 3268, "tcp", 4, 3000, 40000},
		{"file server", p.allClients, p.fileSrv, 445, "tcp", 26, 60000, 9000000},
		{"intranet", p.allClients, p.appSrv, 443, "tcp", 22, 12000, 2400000},
		{"ERP database", p.admins, p.sqlSrv, 1433, "tcp", 7, 4000, 600000},
		{"app to db", p.appSrv, p.sqlSrv, 1433, "tcp", 18, 8000, 900000},
		{"mail fetch", p.office, p.mailSrv, 993, "tcp", 9, 5000, 700000},
		{"mail send", p.office, p.mailSrv, 587, "tcp", 3, 3000, 400000},
		{"Proxy", p.allClients, p.proxy, 3128, "tcp", 45, 20000, 5000000},
		{"proxy upstream", p.proxy, concat(p.extCDN, p.extCloud), 443, "tcp", 38, 25000, 6000000},
		{"DNS forwarder", p.dcs, p.extDNS, 53, "udp", 24, 200, 1100},
		{"Monitoring", p.monSrv, concat(p.servers, p.proxy, p.revProxy, p.mgmt), 9100, "tcp", 34, 9000, 40000},
		{"Syslog", concat(p.mgmt, p.proxy, p.revProxy), p.monSrv, 514, "udp", 16, 300, 4000},
		{"camera streams", p.cams, p.nvr, 554, "tcp", 48, 400000, 14000000},
		{"NVR backup", p.nvr, p.backupSrv, 445, "tcp", 4, 8000000, 60000000},
		{"server backup", p.backupSrv, concat(p.fileSrv, p.sqlSrv, p.appSrv, p.mailSrv), 445, "tcp", 6, 2000000, 40000000},
		{"reverse proxy", p.revProxy, p.appSrv, 443, "tcp", 27, 15000, 1800000},
		{"edge cache", p.allClients, p.edgeSrv, 443, "tcp", 24, 30000, 3500000},
		{"edge to app", p.edgeSrv, p.appSrv, 443, "tcp", 12, 20000, 900000},
		{"inbound from internet", p.extRemote, p.revProxy, 443, "tcp", 31, 9000, 1400000},
		{"VPN", p.extRemote, p.vpn, 51820, "udp", 12, 40000, 2200000},
		{"DC replication", p.dcs, p.dcs, 445, "tcp", 9, 60000, 1500000},
		{"Admin RDP", p.admins, p.servers, 3389, "tcp", 6, 40000, 3000000},
		{"Admin SSH", p.admins, concat(p.proxy, p.revProxy, p.mgmt), 22, "tcp", 5, 6000, 300000},
		{"NTP", concat(p.allClients, p.servers), p.dcs, 123, "udp", 8, 90, 200},
		{"updates", p.allClients, p.extCloud, 443, "tcp", 10, 100000, 9000000},
	}
}

// bucketFor generates (or reads from cache) every flow of one minute.
func (s *Store) bucketFor(idx int64) []record {
	s.mu.Lock()
	if rec, ok := s.cache[idx]; ok {
		s.mu.Unlock()
		return rec
	}
	s.mu.Unlock()

	rec := s.generate(idx)

	s.mu.Lock()
	if _, ok := s.cache[idx]; !ok {
		s.cache[idx] = rec
		s.recent = append(s.recent, idx)
		for len(s.recent) > cacheLimit {
			delete(s.cache, s.recent[0])
			s.recent = s.recent[1:]
		}
	}
	s.mu.Unlock()
	return rec
}

// generate rolls the flows of one minute - deterministically from the bucket
// index and the seed.
func (s *Store) generate(idx int64) []record {
	rng := rand.New(rand.NewPCG(s.seed, uint64(idx)))
	start := time.Unix(idx*60, 0).UTC()

	// Daily curve: less traffic at night, most around midday.
	hour := float64(start.Hour()) + float64(start.Minute())/60
	load := 0.35 + 0.65*dayCurve(hour)

	out := make([]record, 0, 512)
	for _, c := range s.convos {
		if len(c.Src) == 0 || len(c.Dst) == 0 {
			continue
		}
		n := int(c.PerMin*load*(0.65+0.7*rng.Float64()) + 0.5)
		for i := 0; i < n; i++ {
			src := c.Src[rng.IntN(len(c.Src))]
			dst := c.Dst[rng.IntN(len(c.Dst))]
			if src == dst {
				continue
			}
			bytes := skewedBytes(rng, c.MinBytes, c.MaxBytes)
			out = append(out, record{
				TS:      start.Add(time.Duration(rng.IntN(60)) * time.Second),
				Src:     src,
				Dst:     dst,
				Port:    c.Port,
				Proto:   c.Proto,
				Bytes:   bytes,
				Packets: bytes/900 + 1,
			})
		}
	}
	return out
}

// dayCurve returns a value between 0 and 1, peaking around midday.
func dayCurve(hour float64) float64 {
	switch {
	case hour < 6:
		return 0.15
	case hour < 9:
		return 0.15 + (hour-6)/3*0.75
	case hour < 17:
		return 0.9 + 0.1*(1-absf(hour-13)/4)
	case hour < 21:
		return 0.9 - (hour-17)/4*0.7
	default:
		return 0.2
	}
}

func absf(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// skewedBytes draws a size weighted towards the low end - a few large
// transfers, many small ones.
func skewedBytes(rng *rand.Rand, min, max uint64) uint64 {
	if max <= min {
		return min
	}
	f := rng.Float64()
	f = f * f * f
	return min + uint64(f*float64(max-min))
}

// scan walks every flow in the window that passes the filter. It returns the
// scale-up factor for sampled windows.
func (s *Store) scan(ctx context.Context, q flow.Query, fn func(record)) (uint64, error) {
	first := q.From.Unix() / 60
	last := (q.To.Unix() + 59) / 60
	total := last - first
	if total <= 0 {
		return 1, nil
	}
	step := int64(1)
	if total > maxBuckets {
		step = (total + maxBuckets - 1) / maxBuckets
	}

	checked := 0
	for idx := first; idx < last; idx += step {
		if checked%32 == 0 {
			select {
			case <-ctx.Done():
				return uint64(step), ctx.Err()
			default:
			}
		}
		checked++
		for _, r := range s.bucketFor(idx) {
			if r.TS.Before(q.From) || !r.TS.Before(q.To) {
				continue
			}
			if !s.match(r, q) {
				continue
			}
			fn(r)
		}
	}
	return uint64(step), nil
}

// match applies the port, search, direction and advanced filters.
func (s *Store) match(r record, q flow.Query) bool {
	if q.Port != 0 && r.Port != q.Port {
		return false
	}
	if !filter.Match(q.Filter, filterRow{rec: r, store: s}) {
		return false
	}
	if q.Search == "" {
		return true
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	switch q.Direction {
	case flow.DirSrc:
		return s.endpointMatches(r.Src, needle)
	case flow.DirDst:
		return s.endpointMatches(r.Dst, needle)
	default:
		return s.endpointMatches(r.Src, needle) || s.endpointMatches(r.Dst, needle)
	}
}

// lookup returns the demo device of addr with a user-entered name applied.
func (s *Store) lookup(addr string) device {
	d := s.topo.lookup(addr)
	if n, ok := s.Dir.Name(addr); ok {
		d.Name = n
	}
	return d
}

// NameInfo tells where the name of addr comes from: "manual" or "demo".
func (s *Store) NameInfo(addr string) (name, source string, at time.Time) {
	if n, ok := s.Dir.Name(addr); ok {
		return n, "manual", time.Time{}
	}
	if d := s.topo.lookup(addr); d.Name != "" {
		return d.Name, "demo", time.Time{}
	}
	return "", "", time.Time{}
}

// endpointMatches compares the search term against address, name and group.
func (s *Store) endpointMatches(addr, needle string) bool {
	d := s.lookup(addr)
	if strings.Contains(strings.ToLower(d.Addr), needle) {
		return true
	}
	if d.Name != "" && strings.Contains(strings.ToLower(d.Name), needle) {
		return true
	}
	return strings.Contains(strings.ToLower(d.Group), needle)
}

// key resolves an address at the resolution the query asks for.
func (s *Store) key(addr string, q flow.Query) flow.NodeKey {
	d := s.lookup(addr)
	if q.IsExpanded(d.Group) {
		return flow.NodeKey{Kind: flow.KindDevice, Group: d.Group, Addr: d.Addr}
	}
	return flow.NodeKey{Kind: flow.KindGroup, Group: d.Group}
}

// aggKey identifies one aggregate row.
type aggKey struct {
	src, dst string
	port     uint16
	proto    string
	path     string
}

// Aggregate returns the graph edges - the counterpart to the GROUP BY in
// ClickHouse.
func (s *Store) Aggregate(ctx context.Context, q flow.Query) ([]flow.Agg, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	acc := map[aggKey]*flow.Agg{}
	scale, err := s.scan(ctx, q, func(r record) {
		src := s.key(r.Src, q)
		dst := s.key(r.Dst, q)
		path := s.Paths.Path(r.Src, r.Dst)
		k := aggKey{src: src.ID(), dst: dst.ID(), port: r.Port, proto: r.Proto, path: path}
		a, ok := acc[k]
		if !ok {
			a = &flow.Agg{Src: src, Dst: dst, Port: r.Port, Proto: r.Proto, Path: path}
			acc[k] = a
		}
		a.Bytes += r.Bytes
		a.Packets += r.Packets
		a.Flows++
	})
	if err != nil {
		return nil, err
	}

	out := make([]flow.Agg, 0, len(acc))
	for _, a := range acc {
		a.Bytes *= scale
		a.Packets *= scale
		a.Flows *= scale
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

// Groups returns every group that was active during the window.
func (s *Store) Groups(ctx context.Context, q flow.Query) ([]flow.GroupInfo, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	seen := map[string]map[string]struct{}{}
	note := func(addr string) {
		d := s.lookup(addr)
		set, ok := seen[d.Group]
		if !ok {
			set = map[string]struct{}{}
			seen[d.Group] = set
		}
		set[d.Addr] = struct{}{}
	}
	if _, err := s.scan(ctx, q, func(r record) {
		note(r.Src)
		note(r.Dst)
	}); err != nil {
		return nil, err
	}

	out := make([]flow.GroupInfo, 0, len(seen))
	for name, set := range seen {
		info := flow.GroupInfo{Name: name, Devices: len(set), Auto: !s.topo.named(name)}
		if block, ok := s.topo.block(name); ok {
			info.Role = block.Role
			info.Site = block.Site
		}
		// Private when every address we saw is private.
		info.Private = true
		for addr := range set {
			if !flow.IsInternal(addr) {
				info.Private = false
				break
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Devices returns the devices of the given groups during the window.
func (s *Store) Devices(ctx context.Context, q flow.Query, groups map[string]bool) ([]flow.DeviceInfo, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	seen := map[string]flow.DeviceInfo{}
	note := func(addr string) {
		d := s.lookup(addr)
		if !groups[d.Group] {
			return
		}
		seen[d.Addr] = flow.DeviceInfo{Addr: d.Addr, Group: d.Group, Name: d.Name}
	}
	if _, err := s.scan(ctx, q, func(r record) {
		note(r.Src)
		note(r.Dst)
	}); err != nil {
		return nil, err
	}

	out := make([]flow.DeviceInfo, 0, len(seen))
	for _, d := range seen {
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

// peerKey identifies one row of the role statistics.
type peerKey struct {
	addr  string
	port  uint16
	proto string
}

// ServicePeers counts, per device of an expanded group and per port, the
// distinct peers - always at address level, no matter whether the peer is
// currently drawn collapsed. In ClickHouse this is a uniq(SrcAddr) with
// GROUP BY DstAddr, DstPort.
func (s *Store) ServicePeers(ctx context.Context, q flow.Query) ([]flow.PeerCount, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if len(q.Expanded) == 0 {
		return nil, nil
	}
	acc := map[peerKey]map[string]struct{}{}
	if _, err := s.scan(ctx, q, func(r record) {
		d := s.lookup(r.Dst)
		if !q.IsExpanded(d.Group) {
			return
		}
		k := peerKey{addr: d.Addr, port: r.Port, proto: r.Proto}
		set, ok := acc[k]
		if !ok {
			set = map[string]struct{}{}
			acc[k] = set
		}
		set[r.Src] = struct{}{}
	}); err != nil {
		return nil, err
	}

	out := make([]flow.PeerCount, 0, len(acc))
	for k, set := range acc {
		out = append(out, flow.PeerCount{Addr: k.addr, Port: k.port, Proto: k.proto, Peers: len(set)})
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
// device - not merely the group name. In ClickHouse this would be a DISTINCT
// NetName with a WHERE on the address.
func (s *Store) GroupsWithDevice(ctx context.Context, q flow.Query) ([]string, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	if needle == "" {
		return nil, nil
	}
	seen := map[string]struct{}{}
	note := func(addr string) {
		d := s.lookup(addr)
		if strings.Contains(strings.ToLower(d.Addr), needle) ||
			(d.Name != "" && strings.Contains(strings.ToLower(d.Name), needle)) {
			seen[d.Group] = struct{}{}
		}
	}
	// Only the search term matters for the hit list, not the direction:
	// someone searching for dc01 wants that group open.
	plain := q
	plain.Search = ""
	if _, err := s.scan(ctx, plain, func(r record) {
		note(r.Src)
		note(r.Dst)
	}); err != nil {
		return nil, err
	}

	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// convKey identifies one device-level conversation.
type convKey struct {
	src, dst string
	port     uint16
	proto    string
}

// Conversations returns every device pair and server port of the window,
// with first and last sighting - the input to the coverage view.
func (s *Store) Conversations(ctx context.Context, q flow.Query) ([]flow.Conversation, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	acc := map[convKey]*flow.Conversation{}
	scale, err := s.scan(ctx, q, func(r record) {
		k := convKey{src: r.Src, dst: r.Dst, port: r.Port, proto: r.Proto}
		c, ok := acc[k]
		if !ok {
			src := s.lookup(r.Src)
			dst := s.lookup(r.Dst)
			sb, _ := s.topo.block(src.Group)
			db, _ := s.topo.block(dst.Group)
			c = &flow.Conversation{
				SrcAddr: src.Addr, SrcName: src.Name, SrcGroup: src.Group, SrcSite: sb.Site, SrcRole: sb.Role,
				DstAddr: dst.Addr, DstName: dst.Name, DstGroup: dst.Group, DstSite: db.Site, DstRole: db.Role,
				Port: r.Port, Proto: r.Proto, FirstSeen: r.TS, LastSeen: r.TS,
			}
			acc[k] = c
		}
		c.Bytes += r.Bytes
		c.Flows++
		if r.TS.Before(c.FirstSeen) {
			c.FirstSeen = r.TS
		}
		if r.TS.After(c.LastSeen) {
			c.LastSeen = r.TS
		}
	})
	if err != nil {
		return nil, err
	}
	out := make([]flow.Conversation, 0, len(acc))
	for _, c := range acc {
		c.Bytes *= scale
		c.Flows *= scale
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

// SampleFactor reports the factor a window is scaled up by. Large windows
// are not generated minute by minute.
func (s *Store) SampleFactor(q flow.Query) int {
	_ = q.Validate()
	total := (q.To.Unix()+59)/60 - q.From.Unix()/60
	if total <= maxBuckets {
		return 1
	}
	return int((total + maxBuckets - 1) / maxBuckets)
}

// Ping always succeeds for the demo store.
func (s *Store) Ping(context.Context) error { return nil }

// Close has nothing to release - the store only holds memory.
func (s *Store) Close() error { return nil }
