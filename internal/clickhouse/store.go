// Package clickhouse implements flow.Store on top of Akvorado's flows table.
//
// It talks to ClickHouse over its HTTP interface (port 8123) with the
// standard library only. One query per time window loads every device-level
// conversation, aggregated in ClickHouse; all Store methods then work on that
// result in memory, the same way the demo store works on its generated flows.
// A short cache shares the result between the several Store calls one API
// request makes.
package clickhouse

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/filter"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
	"github.com/akvarelo/akvarelo/internal/networks"
)

// MaxRecords caps the conversations one window loads, largest first.
const MaxRecords = 200_000

// cacheTTL is how long a loaded window is reused.
const cacheTTL = 30 * time.Second

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// record is one conversation: client to server on a server port, both
// directions of the traffic summed up.
type record struct {
	Src, Dst              string
	SrcNet, DstNet        string // Akvorado network name, empty if none
	SrcRole, DstRole      string
	SrcSite, DstSite      string
	Port                  uint16
	Proto                 string
	SrcAS, DstAS          uint32
	SrcASName, DstASName  string
	SrcOther, DstOther    bool   // public end outside the largest AS: group OtherAS
	Exporter              string // Akvorado ExporterName
	Path                  string // netpath.Local, Core, Firewall, Internet; "" without config
	Bytes, Packets, Flows uint64
	First, Last           time.Time
}

func (r record) srcGroup() string { return group(r.Src, r.SrcNet, r.SrcAS, r.SrcASName, r.SrcOther) }
func (r record) dstGroup() string { return group(r.Dst, r.DstNet, r.DstAS, r.DstASName, r.DstOther) }

// OtherAS is the one node for public addresses outside the TopAS largest
// autonomous systems of the window (and those without a known AS), so the
// first view shows a handful of providers instead of thousands of /24s. A
// filter (as:, addr:, ...) still reaches every single one.
const OtherAS = "AS*"

// TopAS is how many autonomous systems keep a node of their own.
const TopAS = 5

// foldAS marks the public ends outside the TopAS largest AS by bytes.
func foldAS(recs []record) {
	public := func(addr, net string) bool {
		return net == "" && flow.SpecialGroup(addr) == "" && !flow.IsInternal(addr)
	}
	bytes := map[uint32]uint64{}
	for _, r := range recs {
		if r.SrcAS != 0 && public(r.Src, r.SrcNet) {
			bytes[r.SrcAS] += r.Bytes
		}
		if r.DstAS != 0 && public(r.Dst, r.DstNet) {
			bytes[r.DstAS] += r.Bytes
		}
	}
	ranked := make([]uint32, 0, len(bytes))
	for as := range bytes {
		ranked = append(ranked, as)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if bytes[ranked[i]] != bytes[ranked[j]] {
			return bytes[ranked[i]] > bytes[ranked[j]]
		}
		return ranked[i] < ranked[j]
	})
	top := map[uint32]bool{}
	for _, as := range ranked[:min(TopAS, len(ranked))] {
		top[as] = true
	}
	for i := range recs {
		r := &recs[i]
		r.SrcOther = public(r.Src, r.SrcNet) && !top[r.SrcAS]
		r.DstOther = public(r.Dst, r.DstNet) && !top[r.DstAS]
	}
}

// group names the bubble an address belongs to: its Akvorado network, a
// special range, for public addresses the autonomous system (one node for a
// whole provider or scanner instead of one per /24), else the /24.
func group(addr, net string, as uint32, asName string, other bool) string {
	if net != "" {
		return net
	}
	if g := flow.SpecialGroup(addr); g != "" {
		return g
	}
	if other {
		return OtherAS
	}
	if as != 0 && !flow.IsInternal(addr) {
		if asName != "" {
			return fmt.Sprintf("%s (AS%d)", asName, as)
		}
		return fmt.Sprintf("AS%d", as)
	}
	return flow.AutoGroup(addr)
}

type window struct {
	from, to int64
	pre      string // prefilter condition, see prefilter.go
	needle   string
}

type cached struct {
	at   time.Time
	recs []record
}

// Store reads flows from ClickHouse.
type Store struct {
	endpoint string
	cfg      config.ClickHouseConfig
	services map[int]string
	client   *http.Client
	log      *slog.Logger
	names    *resolver
	// Paths marks every conversation with the way it takes (core, firewall,
	// ...). Nil switches that off. Set before the first query.
	Paths *netpath.Live
	// Nets names, roles and sites networks from the list at query time, so
	// a change applies to past flows too. Akvorado's stored attributes,
	// fixed when a flow arrived, are the fallback for addresses it misses.
	Nets *networks.Live
	// Dir holds names and extra addresses entered by users; they win over
	// reverse DNS.
	Dir *flow.Directory
	// noASNames is set once the asns dictionary turned out to be missing.
	noASNames atomic.Bool
	// noASPrefixes is set once the asn_prefixes dictionary (the appliance's
	// AS table; Akvorado fills the AS columns itself) turned out missing.
	noASPrefixes atomic.Bool
	// noRollup is set once the rollup table turned out to be missing.
	noRollup atomic.Bool

	mu    sync.Mutex
	cache map[window]cached
}

// New prepares the store; it does not connect yet (see Ping).
func New(cfg config.ClickHouseConfig, services map[int]string, log *slog.Logger) (*Store, error) {
	if !identRE.MatchString(cfg.Database) || !identRE.MatchString(cfg.Table) ||
		(cfg.Rollup != "" && !identRE.MatchString(cfg.Rollup)) {
		return nil, fmt.Errorf("clickhouse: database %q / table %q / rollup %q: only letters, digits and _", cfg.Database, cfg.Table, cfg.Rollup)
	}
	ep, err := endpoint(cfg.Addr)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Store{
		endpoint: ep,
		cfg:      cfg,
		services: services,
		client:   &http.Client{Timeout: cfg.Timeout},
		log:      log,
		names:    newResolver(cfg.ReverseDNS),
		cache:    map[window]cached{},
	}, nil
}

// endpoint turns the configured address into the HTTP URL. "host:9000" (the
// native port, as in older configs) is mapped to the HTTP port 8123.
func endpoint(addr string) (string, error) {
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		u, err := url.Parse(addr)
		if err != nil {
			return "", fmt.Errorf("clickhouse addr %q: %w", addr, err)
		}
		return strings.TrimRight(u.String(), "/") + "/", nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = addr, "8123"
	}
	if port == "9000" {
		port = "8123"
	}
	return "http://" + net.JoinHostPort(host, port) + "/", nil
}

// Endpoint reports the HTTP URL in use, for logging.
func (s *Store) Endpoint() string { return s.endpoint }

// query runs one statement and streams the JSONEachRow answer to fn.
func (s *Store) query(ctx context.Context, sql string, params map[string]string, fn func([]byte) error) error {
	v := url.Values{}
	v.Set("database", s.cfg.Database)
	v.Set("readonly", "2") // read only, but settings below may still be set
	v.Set("output_format_json_quote_64bit_integers", "0")
	for k, p := range params {
		v.Set("param_"+k, p)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint+"?"+v.Encode(), strings.NewReader(sql))
	if err != nil {
		return err
	}
	if s.cfg.Username != "" {
		req.Header.Set("X-ClickHouse-User", s.cfg.Username)
	}
	if s.cfg.Password != "" {
		req.Header.Set("X-ClickHouse-Key", s.cfg.Password)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("clickhouse: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("clickhouse: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if fn == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		if err := fn(sc.Bytes()); err != nil {
			return err
		}
	}
	return sc.Err()
}

// Ping checks the connection and that the table has the columns Akvarelo
// reads.
func (s *Store) Ping(ctx context.Context) error {
	sql := fmt.Sprintf(`SELECT TimeReceived, SamplingRate, SrcAddr, DstAddr, SrcPort, DstPort, Proto,
  Bytes, Packets, SrcNetName, DstNetName, SrcNetRole, DstNetRole, SrcNetSite, DstNetSite
FROM %s LIMIT 0 FORMAT JSONEachRow`, s.cfg.Table)
	return s.query(ctx, sql, nil, nil)
}

// Close releases idle connections.
func (s *Store) Close() error {
	s.client.CloseIdleConnections()
	return nil
}

// The direction of a flow is normalised to client -> server. Each end gets a
// rank: a port from the service table 2, any port below the dynamic range 1,
// a dynamic (ephemeral) port 0. The higher rank is the server; on a tie the
// lower port is. When the source wins, the flow is a reply and both ends swap.
// Ephemeral client ports disappear from the grouping that way. A multicast
// destination (ff00::/8, 224.0.0.0/4) is never a client, so those flows keep
// their direction (DHCPv6 546 -> 547, for example).
//
// The dynamic range starts at 32768 (Linux; Windows, macOS and the IANA use
// 49152). TCP/UDP with both ends in it names no service (scans, P2P, passive
// FTP, RTP, NAT traversal): those land on port 0, shown as "tcp/high",
// instead of one edge label per random port.
const loadSQL = `SELECT * EXCEPT (src_as0, dst_as0),
  %s AS src_as,
  %s AS dst_as,
  %s AS src_as_name,
  %s AS dst_as_name
FROM (WITH
  DstAddr >= toIPv6('ff00::')
    OR (DstAddr >= toIPv6('::ffff:224.0.0.0') AND DstAddr <= toIPv6('::ffff:239.255.255.255')) AS dst_multicast,
  if(has({svc:Array(UInt16)}, SrcPort), 2, if(SrcPort < 32768, 1, 0)) AS src_rank,
  if(has({svc:Array(UInt16)}, DstPort), 2, if(DstPort < 32768, 1, 0)) AS dst_rank,
  SrcPort != 0 AND NOT dst_multicast
    AND (src_rank > dst_rank OR (src_rank = dst_rank AND SrcPort < DstPort)) AS swap,
  Proto IN (6, 17) AND src_rank = 0 AND dst_rank = 0 AS high
SELECT
  IPv6NumToString(if(swap, DstAddr, SrcAddr)) AS src,
  IPv6NumToString(if(swap, SrcAddr, DstAddr)) AS dst,
  if(swap, DstNetName, SrcNetName) AS src_net,
  if(swap, SrcNetName, DstNetName) AS dst_net,
  if(swap, DstNetRole, SrcNetRole) AS src_role,
  if(swap, SrcNetRole, DstNetRole) AS dst_role,
  if(swap, DstNetSite, SrcNetSite) AS src_site,
  if(swap, SrcNetSite, DstNetSite) AS dst_site,
  if(swap, DstAS, SrcAS) AS src_as0,
  if(swap, SrcAS, DstAS) AS dst_as0,
  ExporterName AS exporter,
  Proto AS proto,
  if(high, 0, if(swap, SrcPort, DstPort)) AS port,
  sum(Bytes * SamplingRate) AS bytes,
  sum(Packets * SamplingRate) AS packets,
  %s AS flows,
  toUnixTimestamp(min(TimeReceived)) AS first,
  toUnixTimestamp(max(TimeReceived)) AS last
FROM %s
WHERE TimeReceived >= toDateTime({from:UInt32}) AND TimeReceived < toDateTime({to:UInt32})%s
GROUP BY src, dst, src_net, dst_net, src_role, dst_role, src_site, dst_site, src_as0, dst_as0, exporter, proto, port
ORDER BY bytes DESC
LIMIT %d)
FORMAT JSONEachRow`

type row struct {
	Src       string `json:"src"`
	Dst       string `json:"dst"`
	SrcNet    string `json:"src_net"`
	DstNet    string `json:"dst_net"`
	SrcRole   string `json:"src_role"`
	DstRole   string `json:"dst_role"`
	SrcSite   string `json:"src_site"`
	DstSite   string `json:"dst_site"`
	SrcAS     uint32 `json:"src_as"`
	DstAS     uint32 `json:"dst_as"`
	SrcASName string `json:"src_as_name"`
	DstASName string `json:"dst_as_name"`
	Exporter  string `json:"exporter"`
	Proto     uint8  `json:"proto"`
	Port      uint16 `json:"port"`
	Bytes     uint64 `json:"bytes"`
	Packets   uint64 `json:"packets"`
	Flows     uint64 `json:"flows"`
	First     int64  `json:"first"`
	Last      int64  `json:"last"`
}

// servicePorts renders the service table's ports as a ClickHouse array.
func (s *Store) servicePorts() string {
	ports := make([]int, 0, len(s.services))
	for p := range s.services {
		if p > 0 && p <= 65535 {
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(p)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// name returns the device name of addr: entered by a user, else from PTR.
func (s *Store) name(addr string) string {
	if n, ok := s.Dir.Name(addr); ok {
		return n
	}
	return s.names.name(addr)
}

// NameInfo tells where the name of addr comes from: "manual", "ptr" or ""
// (none yet), and when the PTR answer was fetched.
func (s *Store) NameInfo(addr string) (name, source string, at time.Time) {
	if n, ok := s.Dir.Name(addr); ok {
		return n, "manual", time.Time{}
	}
	s.names.mu.Lock()
	e := s.names.cache[addr]
	s.names.mu.Unlock()
	if e.name != "" {
		return e.name, "ptr", e.at
	}
	return "", "", e.at
}

// Forget drops cached windows, so changed device entries apply at once.
func (s *Store) Forget() {
	s.mu.Lock()
	clear(s.cache)
	s.mu.Unlock()
}

// load returns the conversations of the window, cached briefly: all of
// them, or with a prefilter condition (pre, params) a superset of those a
// scan keeps.
func (s *Store) load(ctx context.Context, from, to time.Time, pre string, preParams map[string]string) ([]record, error) {
	w := window{from: from.Unix(), to: to.Unix(), pre: pre, needle: preParams["needle"]}
	s.mu.Lock()
	if c, ok := s.cache[w]; ok && time.Since(c.at) < cacheTTL {
		s.mu.Unlock()
		return c.recs, nil
	}
	s.mu.Unlock()

	started := time.Now()
	var recs []record
	// Long windows read the hourly sums: a week of raw flows is hundreds of
	// millions of rows. The window then starts at the full hour.
	table, flows, qfrom := s.cfg.Table, "count()", w.from
	useRollup := s.cfg.Rollup != "" && !s.noRollup.Load() && to.Sub(from) >= s.cfg.RollupAfter
	if useRollup {
		table, flows, qfrom = s.cfg.Rollup, "sum(Flows)", from.Truncate(time.Hour).Unix()
	}
	run := func(withNames, withPrefixes bool) error {
		recs = make([]record, 0, 1024)
		srcAS, dstAS := "src_as0", "dst_as0"
		if withPrefixes {
			// Flows stored before the table was there have AS 0: look the
			// address up now (on the grouped rows, not on every flow).
			srcAS = "if(src_as0 != 0, src_as0, dictGetOrDefault('asn_prefixes', 'asn', tuple(toIPv6(src)), toUInt32(0)))"
			dstAS = "if(dst_as0 != 0, dst_as0, dictGetOrDefault('asn_prefixes', 'asn', tuple(toIPv6(dst)), toUInt32(0)))"
		}
		srcName, dstName := "''", "''"
		if withNames {
			// Akvorado's dictionary of AS names, the one its console uses.
			srcName = "dictGetOrDefault('asns', 'name', src_as, '')"
			dstName = "dictGetOrDefault('asns', 'name', dst_as, '')"
		}
		params := map[string]string{
			"from": strconv.FormatInt(qfrom, 10), "to": strconv.FormatInt(w.to, 10),
			"svc": s.servicePorts(),
		}
		for k, v := range preParams {
			params[k] = v
		}
		return s.query(ctx, fmt.Sprintf(loadSQL, srcAS, dstAS, srcName, dstName, flows, table, pre, MaxRecords), params,
			func(b []byte) error {
				var r row
				if err := json.Unmarshal(b, &r); err != nil {
					return fmt.Errorf("clickhouse: decoding row: %w", err)
				}
				recs = append(recs, record{
					Src: s.Dir.Main(unmap(r.Src)), Dst: s.Dir.Main(unmap(r.Dst)),
					SrcNet: r.SrcNet, DstNet: r.DstNet,
					SrcRole: r.SrcRole, DstRole: r.DstRole,
					SrcSite: r.SrcSite, DstSite: r.DstSite,
					Port: r.Port, Proto: protoName(r.Proto),
					SrcAS: r.SrcAS, DstAS: r.DstAS, SrcASName: r.SrcASName, DstASName: r.DstASName,
					Exporter: r.Exporter, Path: s.Paths.Path(unmap(r.Src), unmap(r.Dst)),
					Bytes: r.Bytes, Packets: r.Packets, Flows: r.Flows,
					First: time.Unix(r.First, 0), Last: time.Unix(r.Last, 0),
				})
				return nil
			})
	}
	withNames, withPrefixes := !s.noASNames.Load(), !s.noASPrefixes.Load()
	err := run(withNames, withPrefixes)
	if err != nil && useRollup && strings.Contains(err.Error(), "UNKNOWN_TABLE") {
		// No rollup table: the raw flows, and do not ask again.
		s.noRollup.Store(true)
		s.log.Warn("clickhouse: no rollup table, reading raw flows", "table", s.cfg.Rollup)
		table, flows, qfrom = s.cfg.Table, "count()", w.from
		err = run(withNames, withPrefixes)
	}
	if err != nil && withPrefixes && strings.Contains(err.Error(), "asn_prefixes") {
		// No AS table: the stored AS numbers only, and do not ask again.
		s.noASPrefixes.Store(true)
		if s.log != nil {
			s.log.Info("clickhouse: no asn_prefixes dictionary, using the stored AS numbers")
		}
		withPrefixes = false
		err = run(withNames, withPrefixes)
	}
	if err != nil && withNames && strings.Contains(err.Error(), "asns") {
		// No AS name dictionary: numbers only, and do not ask again.
		s.noASNames.Store(true)
		if s.log != nil {
			s.log.Warn("clickhouse: no AS names, grouping by AS number", "error", err)
		}
		err = run(false, withPrefixes)
	}
	if err != nil {
		return nil, err
	}
	recs = s.applyNetworks(recs)
	foldAS(recs)
	s.log.Debug("clickhouse window loaded", "from", from, "to", to, "table", table, "prefilter", pre != "", "rows", len(recs), "ms", time.Since(started).Milliseconds())
	if len(recs) >= MaxRecords {
		s.log.Warn("clickhouse window truncated to the largest conversations", "rows", MaxRecords)
	}

	s.mu.Lock()
	for k, c := range s.cache {
		if time.Since(c.at) >= cacheTTL {
			delete(s.cache, k)
		}
	}
	s.cache[w] = cached{at: time.Now(), recs: recs}
	s.mu.Unlock()
	return recs, nil
}

// unmap turns ::ffff:192.0.2.1 back into 192.0.2.1.
// applyNetworks sets the network attributes from the list and merges the
// conversations that only differed in Akvorado's older attributes.
func (s *Store) applyNetworks(recs []record) []record {
	if s.Nets == nil {
		return recs
	}
	set := func(addr string, name, role, site *string) {
		if n, ok := s.Nets.Lookup(addr); ok {
			*name, *role, *site = n.Name, n.Role, n.Site
		}
	}
	at := make(map[record]int, len(recs))
	out := recs[:0]
	for _, r := range recs {
		set(r.Src, &r.SrcNet, &r.SrcRole, &r.SrcSite)
		set(r.Dst, &r.DstNet, &r.DstRole, &r.DstSite)
		k := r
		k.Bytes, k.Packets, k.Flows, k.First, k.Last = 0, 0, 0, time.Time{}, time.Time{}
		i, ok := at[k]
		if !ok {
			at[k] = len(out)
			out = append(out, r)
			continue
		}
		m := &out[i]
		m.Bytes += r.Bytes
		m.Packets += r.Packets
		m.Flows += r.Flows
		if r.First.Before(m.First) {
			m.First = r.First
		}
		if r.Last.After(m.Last) {
			m.Last = r.Last
		}
	}
	return out
}

func unmap(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return s
	}
	return a.Unmap().String()
}

func protoName(p uint8) string {
	switch p {
	case 1:
		return "icmp"
	case 6:
		return "tcp"
	case 17:
		return "udp"
	case 47:
		return "gre"
	case 50:
		return "esp"
	case 58:
		return "icmpv6"
	case 132:
		return "sctp"
	}
	return strconv.Itoa(int(p))
}

// scan walks the window's conversations that pass the query's filters.
func (s *Store) scan(ctx context.Context, q flow.Query, fn func(record)) error {
	pre, preParams := s.prefilter(ctx, q)
	recs, err := s.load(ctx, q.From, q.To, pre, preParams)
	if err != nil {
		return err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	for _, r := range recs {
		if q.Port != 0 && r.Port != q.Port {
			continue
		}
		if !filter.Match(q.Filter, filterRow{r: r, services: s.services, name: s.name, paths: s.Paths}) {
			continue
		}
		if needle != "" {
			srcHit := matches(r.Src, s.name(r.Src), r.srcGroup(), needle)
			dstHit := matches(r.Dst, s.name(r.Dst), r.dstGroup(), needle)
			switch q.Direction {
			case flow.DirSrc:
				if !srcHit {
					continue
				}
			case flow.DirDst:
				if !dstHit {
					continue
				}
			default:
				if !srcHit && !dstHit {
					continue
				}
			}
		}
		fn(r)
	}
	return nil
}

func matches(addr, name, group, needle string) bool {
	return strings.Contains(strings.ToLower(addr), needle) ||
		(name != "" && strings.Contains(strings.ToLower(name), needle)) ||
		strings.Contains(strings.ToLower(group), needle)
}

// filterRow exposes one conversation to the advanced filter.
type filterRow struct {
	r        record
	services map[int]string
	name     func(string) string
	paths    *netpath.Live
}

func scope(addr string) string {
	if flow.IsInternal(addr) {
		return flow.ScopeInternal
	}
	return flow.ScopeExternal
}

func (f filterRow) FilterString(field string) string {
	r := f.r
	switch field {
	case "SrcAddr":
		return r.Src
	case "DstAddr":
		return r.Dst
	case "SrcName":
		return f.name(r.Src)
	case "DstName":
		return f.name(r.Dst)
	case "SrcGroup":
		return r.srcGroup()
	case "DstGroup":
		return r.dstGroup()
	case "SrcSite":
		return r.SrcSite
	case "DstSite":
		return r.DstSite
	case "SrcRole":
		return r.SrcRole
	case "DstRole":
		return r.DstRole
	case "SrcScope":
		return scope(r.Src)
	case "DstScope":
		return scope(r.Dst)
	case "Proto":
		return r.Proto
	case "Service":
		return f.services[int(r.Port)]
	case "Exporter":
		return r.Exporter
	case "Path":
		return r.Path
	case "SrcGw":
		return f.paths.Gateway(r.Src)
	case "DstGw":
		return f.paths.Gateway(r.Dst)
	}
	return ""
}

func (f filterRow) FilterNumber(field string) int64 {
	switch field {
	case "Port":
		return int64(f.r.Port)
	case "Bytes":
		return int64(f.r.Bytes)
	case "SrcAS":
		return int64(f.r.SrcAS)
	case "DstAS":
		return int64(f.r.DstAS)
	}
	return 0
}

func key(addr, group string, q flow.Query) flow.NodeKey {
	if q.IsExpanded(group) {
		return flow.NodeKey{Kind: flow.KindDevice, Group: group, Addr: addr}
	}
	return flow.NodeKey{Kind: flow.KindGroup, Group: group}
}

type aggKey struct {
	src, dst string
	port     uint16
	proto    string
	path     string
}

// Aggregate returns the graph edges at the resolution the query asks for.
func (s *Store) Aggregate(ctx context.Context, q flow.Query) ([]flow.Agg, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	acc := map[aggKey]*flow.Agg{}
	err := s.scan(ctx, q, func(r record) {
		src := key(r.Src, r.srcGroup(), q)
		dst := key(r.Dst, r.dstGroup(), q)
		k := aggKey{src.ID(), dst.ID(), r.Port, r.Proto, r.Path}
		a, ok := acc[k]
		if !ok {
			a = &flow.Agg{Src: src, Dst: dst, Port: r.Port, Proto: r.Proto, Path: r.Path}
			acc[k] = a
		}
		a.Bytes += r.Bytes
		a.Packets += r.Packets
		a.Flows += r.Flows
	})
	if err != nil {
		return nil, err
	}
	out := make([]flow.Agg, 0, len(acc))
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

// Groups returns every group active in the window, with Akvorado's role and
// site.
func (s *Store) Groups(ctx context.Context, q flow.Query) ([]flow.GroupInfo, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	type acc struct {
		info  flow.GroupInfo
		addrs map[string]struct{}
	}
	seen := map[string]*acc{}
	note := func(g, addr, net, role, site string) {
		a, ok := seen[g]
		if !ok {
			auto := net == "" && g == flow.AutoGroup(addr)
			a = &acc{info: flow.GroupInfo{Name: g, Auto: auto, Private: true}, addrs: map[string]struct{}{}}
			seen[g] = a
		}
		if a.info.Role == "" {
			a.info.Role = role
		}
		if a.info.Site == "" {
			a.info.Site = site
		}
		if _, ok := a.addrs[addr]; !ok {
			a.addrs[addr] = struct{}{}
			if !flow.IsInternal(addr) {
				a.info.Private = false
			}
		}
	}
	if err := s.scan(ctx, q, func(r record) {
		note(r.srcGroup(), r.Src, r.SrcNet, r.SrcRole, r.SrcSite)
		note(r.dstGroup(), r.Dst, r.DstNet, r.DstRole, r.DstSite)
	}); err != nil {
		return nil, err
	}
	out := make([]flow.GroupInfo, 0, len(seen))
	for _, a := range seen {
		a.info.Devices = len(a.addrs)
		out = append(out, a.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Devices returns the addresses of the given groups seen in the window.
func (s *Store) Devices(ctx context.Context, q flow.Query, groups map[string]bool) ([]flow.DeviceInfo, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	type key struct{ group, addr string }
	seen := map[key]struct{}{}
	if err := s.scan(ctx, q, func(r record) {
		if g := r.srcGroup(); groups[g] {
			seen[key{g, r.Src}] = struct{}{}
		}
		if g := r.dstGroup(); groups[g] {
			seen[key{g, r.Dst}] = struct{}{}
		}
	}); err != nil {
		return nil, err
	}
	out := make([]flow.DeviceInfo, 0, len(seen))
	for k := range seen {
		out = append(out, flow.DeviceInfo{Addr: k.addr, Group: k.group, Name: s.name(k.addr)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Addr < out[j].Addr
	})
	return out, nil
}

// ServicePeers counts distinct clients per server address and port in the
// expanded groups.
func (s *Store) ServicePeers(ctx context.Context, q flow.Query) ([]flow.PeerCount, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if len(q.Expanded) == 0 {
		return nil, nil
	}
	type pk struct {
		addr  string
		port  uint16
		proto string
	}
	acc := map[pk]map[string]struct{}{}
	if err := s.scan(ctx, q, func(r record) {
		if !q.IsExpanded(r.dstGroup()) {
			return
		}
		k := pk{r.Dst, r.Port, r.Proto}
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

// GroupsWithDevice returns the groups in which the search term matches an
// address.
func (s *Store) GroupsWithDevice(ctx context.Context, q flow.Query) ([]string, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	if needle == "" {
		return nil, nil
	}
	plain := q
	plain.Search = ""
	seen := map[string]struct{}{}
	if err := s.scan(ctx, plain, func(r record) {
		if matches(r.Src, s.name(r.Src), "", needle) {
			seen[r.srcGroup()] = struct{}{}
		}
		if matches(r.Dst, s.name(r.Dst), "", needle) {
			seen[r.dstGroup()] = struct{}{}
		}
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

// Conversations lists every device pair and server port of the window, for
// the coverage view.
func (s *Store) Conversations(ctx context.Context, q flow.Query) ([]flow.Conversation, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	type ck struct {
		src, dst string
		port     uint16
		proto    string
	}
	acc := map[ck]*flow.Conversation{}
	if err := s.scan(ctx, q, func(r record) {
		k := ck{r.Src, r.Dst, r.Port, r.Proto}
		c, ok := acc[k]
		if !ok {
			c = &flow.Conversation{
				SrcAddr: r.Src, SrcName: s.name(r.Src), SrcGroup: r.srcGroup(), SrcSite: r.SrcSite, SrcRole: r.SrcRole,
				DstAddr: r.Dst, DstName: s.name(r.Dst), DstGroup: r.dstGroup(), DstSite: r.DstSite, DstRole: r.DstRole,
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
	out := make([]flow.Conversation, 0, len(acc))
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

var _ flow.Store = (*Store)(nil)
var _ flow.ConversationSource = (*Store)(nil)
