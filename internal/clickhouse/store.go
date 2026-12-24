// Package clickhouse implements flow.Store on top of a flows table in
// Akvorado's layout, as the appliance's collector and Akvorado write it.
//
// It talks to ClickHouse over its HTTP interface (port 8123) with the
// standard library only. One query per time window loads every device-level
// conversation, aggregated in ClickHouse; flow.Reader then answers all Store
// methods from that result in memory.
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
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
	"github.com/akvarelo/akvarelo/internal/networks"
)

// MaxRecords caps the conversations one window loads, largest first.
const MaxRecords = 200_000

// cacheTTL is how long a loaded window is reused.
const cacheTTL = 30 * time.Second

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// record is one conversation as loaded, before its ends are put into
// groups (see groups).
type record struct {
	Src, Dst              string
	SrcNet, DstNet        string // network name, empty if none
	SrcRole, DstRole      string
	SrcSite, DstSite      string
	Port                  uint16
	Proto                 string
	SrcAS, DstAS          uint32
	SrcASName, DstASName  string
	SrcOther, DstOther    string // provider of a public end in the group OtherAS, "" elsewhere
	Exporter              string // column ExporterName
	Path                  string // netpath.Local, Core, Firewall, Internet; "" without config
	Bytes, Packets, Flows uint64
	First, Last           time.Time
}

// flowRecord puts both ends into their groups.
func (r record) flowRecord() flow.Record {
	end := func(addr, net, role, site string, as uint32, asName, other string) flow.End {
		g := group(addr, net, as, asName, other)
		return flow.End{Addr: addr, Group: g, Auto: net == "" && g == flow.AutoGroup(addr), Role: role, Site: site, AS: as, Provider: other}
	}
	return flow.Record{
		Src:  end(r.Src, r.SrcNet, r.SrcRole, r.SrcSite, r.SrcAS, r.SrcASName, r.SrcOther),
		Dst:  end(r.Dst, r.DstNet, r.DstRole, r.DstSite, r.DstAS, r.DstASName, r.DstOther),
		Port: r.Port, Proto: r.Proto, Path: r.Path, Exporter: r.Exporter,
		Bytes: r.Bytes, Packets: r.Packets, Flows: r.Flows, First: r.First, Last: r.Last,
	}
}

// OtherAS is the one node for public addresses outside the TopAS largest
// autonomous systems of the window (and those without a known AS), so the
// first view shows a handful of providers instead of thousands of /24s.
// Opened, it shows the providers (flow.End.Provider), and a search for one of
// them its addresses. A filter (as:, addr:, ...) still reaches every one.
const OtherAS = "AS*"

// TopAS is how many autonomous systems keep a node of their own.
const TopAS = 5

// Inside OtherAS the next moreAS systems are drawn one by one, the rest as
// one node.
const (
	moreAS         = 40
	otherProviders = "other providers"
	unknownAS      = "unknown AS"
)

// foldAS puts the public ends outside the TopAS largest AS by bytes into
// OtherAS, each with its provider.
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
	rank := make(map[uint32]int, len(ranked))
	for i, as := range ranked {
		rank[as] = i
	}
	other := func(addr, net string, as uint32, name string) string {
		switch {
		case !public(addr, net):
			return ""
		case as == 0:
			return unknownAS
		case rank[as] < TopAS:
			return ""
		case rank[as] < TopAS+moreAS:
			return asLabel(as, name)
		}
		return otherProviders
	}
	for i := range recs {
		r := &recs[i]
		r.SrcOther = other(r.Src, r.SrcNet, r.SrcAS, r.SrcASName)
		r.DstOther = other(r.Dst, r.DstNet, r.DstAS, r.DstASName)
	}
}

// asLabel names an autonomous system.
func asLabel(as uint32, name string) string {
	if name != "" {
		return fmt.Sprintf("%s (AS%d)", name, as)
	}
	return fmt.Sprintf("AS%d", as)
}

// group names the bubble an address belongs to: its network, a
// special range, for public addresses the autonomous system (one node for a
// whole provider or scanner instead of one per /24), else the /24.
func group(addr, net string, as uint32, asName, other string) string {
	if net != "" {
		return net
	}
	if g := flow.SpecialGroup(addr); g != "" {
		return g
	}
	if other != "" {
		return OtherAS
	}
	if as != 0 && !flow.IsInternal(addr) {
		return asLabel(as, asName)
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
	recs []flow.Record
}

// Store reads flows from ClickHouse.
type Store struct {
	flow.Reader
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
	// a change applies to past flows too. The attributes stored with the
	// flows are the fallback for addresses it misses.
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
	s := &Store{
		endpoint: ep,
		cfg:      cfg,
		services: services,
		client:   &http.Client{Timeout: cfg.Timeout},
		log:      log,
		names:    newResolver(cfg.ReverseDNS),
		cache:    map[window]cached{},
	}
	s.Reader = flow.Reader{Source: s, Services: services}
	return s, nil
}

// endpoint turns the configured address into the HTTP URL; without
// a port it is 8123, ClickHouse's HTTP interface.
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
	return "http://" + net.JoinHostPort(host, port) + "/", nil
}

// Endpoint reports the HTTP URL in use, for logging.
func (s *Store) Endpoint() string { return s.endpoint }

// query runs one read-only statement and streams the JSONEachRow answer
// to fn.
func (s *Store) query(ctx context.Context, sql string, params map[string]string, fn func([]byte) error) error {
	v := url.Values{}
	v.Set("readonly", "2") // read only, but settings below may still be set
	v.Set("output_format_json_quote_64bit_integers", "0")
	for k, p := range params {
		v.Set("param_"+k, p)
	}
	return s.send(ctx, s.client, v, strings.NewReader(sql), fn)
}

func (s *Store) send(ctx context.Context, client *http.Client, v url.Values, body io.Reader, fn func([]byte) error) error {
	v.Set("database", s.cfg.Database)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint+"?"+v.Encode(), body)
	if err != nil {
		return err
	}
	if s.cfg.Username != "" {
		req.Header.Set("X-ClickHouse-User", s.cfg.Username)
	}
	if s.cfg.Password != "" {
		req.Header.Set("X-ClickHouse-Key", s.cfg.Password)
	}
	resp, err := client.Do(req)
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
// rank: a port a user named for this device 3, a port from the service table
// 2, any port below the dynamic range 1, a dynamic (ephemeral) port 0, as is
// port 0, which only says that the exporter did not know the port. The higher
// rank is the server; on a tie the lower port is. When the source wins, the flow is a reply and both ends swap.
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
  %s AS src_rank,
  %s AS dst_rank,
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

// rank is the SQL for the rank of one end ("Src" or "Dst"), see loadSQL.
func (s *Store) rank(end string) string {
	named := ""
	var ports, tuples []string
	for _, d := range s.Dir.Services() {
		a, err := netip.ParseAddr(d.Addr)
		if err != nil {
			continue
		}
		ports = append(ports, strconv.Itoa(int(d.Port)))
		tuples = append(tuples, fmt.Sprintf("(toIPv6('%s'), %d, %d)", a, protoNumber(d.Proto), d.Port))
	}
	if len(tuples) > 0 {
		// The port alone rules out nearly every flow.
		named = fmt.Sprintf("%[1]sPort IN (%[2]s) AND (%[1]sAddr, Proto, %[1]sPort) IN (%[3]s), 3, ",
			end, strings.Join(ports, ", "), strings.Join(tuples, ", "))
	}
	return fmt.Sprintf("multiIf(%[2]shas({svc:Array(UInt16)}, %[1]sPort), 2, %[1]sPort BETWEEN 1 AND 32767, 1, 0)", end, named)
}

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

// DeviceName returns the name of addr: entered by a user, else from PTR.
func (s *Store) DeviceName(addr string) string {
	if n, ok := s.Dir.Name(addr); ok {
		return n
	}
	return s.names.name(addr)
}

// DeviceService returns the name a user gave this port of addr.
func (s *Store) DeviceService(addr, proto string, port uint16) (string, bool) {
	return s.Dir.Service(addr, proto, port)
}

// Gateway returns where addr terminates; "" without gateways in the list.
func (s *Store) Gateway(addr string) string { return s.Paths.Gateway(addr) }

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
func (s *Store) load(ctx context.Context, from, to time.Time, pre string, preParams map[string]string) ([]flow.Record, error) {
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
			// The dictionary of AS names, as Akvorado and the appliance have it.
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
		return s.query(ctx, fmt.Sprintf(loadSQL, srcAS, dstAS, srcName, dstName, s.rank("Src"), s.rank("Dst"), flows, table, pre, MaxRecords), params,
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
		s.log.Info("clickhouse: no asn_prefixes dictionary, using the stored AS numbers")
		withPrefixes = false
		err = run(withNames, withPrefixes)
	}
	if err != nil && withNames && strings.Contains(err.Error(), "asns") {
		// No AS name dictionary: numbers only, and do not ask again.
		s.noASNames.Store(true)
		s.log.Warn("clickhouse: no AS names, grouping by AS number", "error", err)
		err = run(false, withPrefixes)
	}
	if err != nil {
		return nil, err
	}
	recs = s.applyNetworks(recs)
	foldAS(recs)
	out := make([]flow.Record, len(recs))
	for i, r := range recs {
		out[i] = r.flowRecord()
	}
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
	s.cache[w] = cached{at: time.Now(), recs: out}
	s.mu.Unlock()
	return out, nil
}

// applyNetworks sets the network attributes from the list and merges the
// conversations that only differed in the attributes stored with them.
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

// unmap turns ::ffff:192.0.2.1 back into 192.0.2.1.
func unmap(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return s
	}
	return a.Unmap().String()
}

// protoNumber is the reverse of protoName for the protocols with ports.
func protoNumber(name string) uint8 {
	if name == "udp" {
		return 17
	}
	return 6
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

// Records walks the window's conversations (see flow.Source).
func (s *Store) Records(ctx context.Context, q flow.Query, fn func(flow.Record)) error {
	pre, preParams := s.prefilter(ctx, q)
	recs, err := s.load(ctx, q.From, q.To, pre, preParams)
	if err != nil {
		return err
	}
	for _, r := range recs {
		fn(r)
	}
	return nil
}

var _ flow.Store = (*Store)(nil)
var _ flow.ConversationSource = (*Store)(nil)
