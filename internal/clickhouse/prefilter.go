package clickhouse

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
)

// The search box and the port filter are applied in Go, on the loaded
// window (names, groups and the network list live here, not in ClickHouse).
// For long windows loading everything takes seconds, so the store first
// turns the search into a WHERE condition: the addresses whose name
// matches, the prefixes of matching networks, and address text. The
// condition only narrows the rows ClickHouse sends; Go still decides on
// every row exactly as before, so it has to hold for every row that can
// match (a superset). When that is not certain, there is no condition.

const (
	maxPrefilterAddrs = 2000
	forwardWait       = time.Second
)

var (
	ipLikeRE   = regexp.MustCompile(`^[0-9.]+$`)
	hostLikeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	asLikeRE   = regexp.MustCompile(`^a?s?[0-9]*$`)
)

// prefilter returns the condition (with " AND " in front) and its
// parameters, or "" when the whole window has to be loaded.
func (s *Store) prefilter(ctx context.Context, q flow.Query) (string, map[string]string) {
	var parts []string
	params := map[string]string{}

	if q.Port != 0 {
		parts = append(parts, fmt.Sprintf("(SrcPort = %d OR DstPort = %d)", q.Port, q.Port))
	}
	if ports := s.portsOf(q.Service); len(ports) > 0 {
		list := strings.Join(ports, ", ")
		parts = append(parts, fmt.Sprintf("(SrcPort IN (%s) OR DstPort IN (%s))", list, list))
	}
	if needle := strings.ToLower(strings.TrimSpace(q.Search)); needle != "" {
		cond, ok := s.searchCondition(ctx, needle)
		if !ok {
			return "", nil
		}
		parts = append(parts, cond)
		params["needle"] = needle
	}
	if len(parts) == 0 {
		return "", nil
	}
	return " AND " + strings.Join(parts, " AND "), params
}

// portsOf returns the ports a service can be on; none when that is open
// (tcp/high, ICMP).
func (s *Store) portsOf(service string) []string {
	if service == "" {
		return nil
	}
	set := map[int]bool{}
	for p, n := range s.services {
		if strings.EqualFold(n, service) {
			set[p] = true
		}
	}
	for _, d := range s.Dir.Services() {
		if strings.EqualFold(d.Name, service) {
			set[int(d.Port)] = true
		}
	}
	// "tcp/50421", the name of a port without one
	if _, n, ok := strings.Cut(service, "/"); ok {
		if p, err := strconv.Atoi(n); err == nil {
			set[p] = true
		}
	}
	ports := make([]string, 0, len(set))
	for p := range set {
		ports = append(ports, strconv.Itoa(p))
	}
	sort.Strings(ports)
	return ports
}

// searchCondition: one end of the conversation matches the needle by
// address, name or group (see flow.Reader). ok is false when no safe condition
// exists.
func (s *Store) searchCondition(ctx context.Context, needle string) (string, bool) {
	// IPv6 text, prefixes and the special groups: load everything.
	if strings.ContainsAny(needle, ":/") {
		return "", false
	}
	for _, g := range []string{"unassigned", "broadcast", "multicast"} {
		if strings.Contains(g, needle) {
			return "", false
		}
	}
	// With AS names any text may match a provider's group.
	if !s.noASNames.Load() && !asLikeRE.MatchString(needle) {
		return "", false
	}

	// Devices by name: user entries, cached PTR names, and the name
	// itself in DNS (a name not looked up yet).
	addrs := map[string]bool{}
	for _, a := range s.Dir.Find(needle) {
		addrs[a] = true
	}
	for _, a := range s.names.find(needle) {
		for _, x := range s.Dir.Addresses(a) {
			addrs[x] = true
		}
	}
	if s.names.wantsForward() && hostLikeRE.MatchString(needle) && !ipLikeRE.MatchString(needle) {
		ctx, cancel := context.WithTimeout(ctx, forwardWait)
		found, _ := net.DefaultResolver.LookupHost(ctx, needle)
		cancel()
		for _, a := range found {
			for _, x := range s.Dir.Addresses(a) {
				addrs[x] = true
			}
		}
	}
	if len(addrs) > maxPrefilterAddrs {
		return "", false
	}

	// Groups from the network list.
	var nets []netip.Prefix
	for _, n := range s.Nets.List() {
		if strings.Contains(strings.ToLower(n.Name), needle) {
			nets = append(nets, n.Prefix.Masked())
		}
	}

	ipLike := ipLikeRE.MatchString(needle)
	if !ipLike && len(addrs) == 0 && len(nets) == 0 && !asLikeRE.MatchString(needle) {
		// A name nobody resolved yet (or nothing at all): only the full
		// window can tell, and it queues the lookups for next time.
		return "", false
	}

	list := make([]string, 0, len(addrs))
	for a := range addrs {
		if p, err := netip.ParseAddr(a); err == nil {
			list = append(list, "toIPv6('"+p.String()+"')")
		}
	}
	sort.Strings(list)

	end := func(e string) string {
		text := fmt.Sprintf("replaceOne(IPv6NumToString(%sAddr), '::ffff:', '')", e)
		c := []string{
			fmt.Sprintf("positionCaseInsensitive(%s, {needle:String}) > 0", text),
			fmt.Sprintf("positionCaseInsensitive(%sNetName, {needle:String}) > 0", e),
			fmt.Sprintf("(%sAS != 0 AND positionCaseInsensitive(concat('as', toString(%sAS)), {needle:String}) > 0)", e, e),
		}
		if ipLike {
			// the automatic /24 group, e.g. "192.0.2.0/24"
			c = append(c, fmt.Sprintf("positionCaseInsensitive(concat(arrayStringConcat(arraySlice(splitByChar('.', %s), 1, 3), '.'), '.0/24'), {needle:String}) > 0", text))
		}
		if len(list) > 0 {
			c = append(c, fmt.Sprintf("%sAddr IN (%s)", e, strings.Join(list, ", ")))
		}
		for _, p := range nets {
			lo, hi := prefixRange(p)
			c = append(c, fmt.Sprintf("(%sAddr BETWEEN toIPv6('%s') AND toIPv6('%s'))", e, lo, hi))
		}
		return strings.Join(c, " OR ")
	}
	return "(" + end("Src") + " OR " + end("Dst") + ")", true
}

// prefixRange returns the first and the last address of p.
func prefixRange(p netip.Prefix) (netip.Addr, netip.Addr) {
	lo := p.Masked().Addr()
	b := lo.AsSlice()
	bits := p.Bits()
	for i := range b {
		for j := 0; j < 8; j++ {
			if i*8+j >= bits {
				b[i] |= 0x80 >> j
			}
		}
	}
	hi, _ := netip.AddrFromSlice(b)
	return lo, hi
}
