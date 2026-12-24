package demo

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
)

// record is a single demo flow.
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
	flow.Reader
	topo   *topology
	convos []convo
	seed   uint64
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
	s := &Store{
		topo:   topo,
		convos: buildConvos(p),
		seed:   0x5f10_1a9e,
		cache:  map[int64][]record{},
	}
	s.Reader = flow.Reader{Source: s, Services: services}
	return s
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
		{"SQL Server instance on a dynamic port", p.workshop, p.sqlSrv, 50421, "tcp", 8, 4000, 500000},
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

// Records walks every flow in the window (see flow.Source). Of a large window
// only every nth minute is generated and scaled up.
func (s *Store) Records(ctx context.Context, q flow.Query, fn func(flow.Record)) error {
	first, last := minutes(q)
	step := int64(s.SampleFactor(q))
	scale := uint64(step)
	for i, idx := 0, first; idx < last; i, idx = i+1, idx+step {
		if i%32 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		for _, r := range s.bucketFor(idx) {
			if r.TS.Before(q.From) || !r.TS.Before(q.To) {
				continue
			}
			port := r.Port
			if s.unnamed(r) {
				port = 0
			}
			fn(flow.Record{
				Src: s.end(r.Src), Dst: s.end(r.Dst), Port: port, Proto: r.Proto,
				Path:  s.Paths.Path(r.Src, r.Dst),
				Bytes: r.Bytes * scale, Packets: r.Packets * scale, Flows: scale,
				First: r.TS, Last: r.TS,
			})
		}
	}
	return nil
}

// unnamed: a high port nobody named; as with real flows, those are not told
// apart (see the ClickHouse store).
func (s *Store) unnamed(r record) bool {
	if _, ok := s.Services[int(r.Port)]; ok || r.Port < 32768 {
		return false
	}
	_, ok := s.DeviceService(r.Dst, r.Proto, r.Port)
	return !ok
}

// ServiceCandidates lists the high ports nobody named yet.
func (s *Store) ServiceCandidates(_ context.Context, since time.Duration) ([]flow.ServiceCandidate, error) {
	type key struct {
		addr, proto string
		port        uint16
	}
	found := map[key]*flow.ServiceCandidate{}
	clients := map[key]map[string]bool{}
	now := time.Now().Unix() / 60
	for idx := now - min(int64(since.Minutes()), 60); idx < now; idx++ {
		for _, r := range s.bucketFor(idx) {
			if !s.unnamed(r) {
				continue
			}
			k := key{r.Dst, r.Proto, r.Port}
			if found[k] == nil {
				found[k] = &flow.ServiceCandidate{Addr: r.Dst, Name: s.DeviceName(r.Dst), Proto: r.Proto, Port: r.Port,
					Guess: "MSSQL", Reason: "demo data"}
				clients[k] = map[string]bool{}
			}
			clients[k][r.Src] = true
			found[k].Flows++
			found[k].Bytes += r.Bytes
		}
	}
	out := []flow.ServiceCandidate{}
	for k, c := range found {
		c.Clients = len(clients[k])
		out = append(out, *c)
	}
	return out, nil
}

// minutes returns the minute buckets of the window, last excluded.
func minutes(q flow.Query) (first, last int64) {
	return q.From.Unix() / 60, (q.To.Unix() + 59) / 60
}

// SampleFactor reports the factor a window is scaled up by. Large windows
// are not generated minute by minute.
func (s *Store) SampleFactor(q flow.Query) int {
	_ = q.Validate()
	first, last := minutes(q)
	return max(1, int((last-first+maxBuckets-1)/maxBuckets))
}

func (s *Store) end(addr string) flow.End {
	g := s.topo.lookup(addr).Group
	b, named := s.topo.block(g)
	return flow.End{Addr: addr, Group: g, Auto: !named, Role: b.Role, Site: b.Site}
}

// DeviceName returns the name of addr: entered by a user, else the demo's.
func (s *Store) DeviceName(addr string) string {
	name, _, _ := s.NameInfo(addr)
	return name
}

// DeviceService returns the name a user gave this port of addr.
func (s *Store) DeviceService(addr, proto string, port uint16) (string, bool) {
	return s.Dir.Service(addr, proto, port)
}

// Gateway returns where addr terminates; "" without gateways in the list.
func (s *Store) Gateway(addr string) string { return s.Paths.Gateway(addr) }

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

// Ping always succeeds for the demo store.
func (s *Store) Ping(context.Context) error { return nil }

// Close has nothing to release - the store only holds memory.
func (s *Store) Close() error { return nil }

var _ flow.Store = (*Store)(nil)
var _ flow.ConversationSource = (*Store)(nil)
