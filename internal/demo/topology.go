// Package demo generates deterministic flow data for the prototype
// (milestone 1). The store implements the same flow.Store interface the
// ClickHouse backend will.
package demo

import (
	"fmt"
	"net/netip"
	"sort"
)

// device is one device of the demo topology.
type device struct {
	Addr  string
	Name  string
	Group string
}

// netBlock is a named network, the way Akvorado knows it from its networks
// configuration. Name, role and site are exactly the attributes Akvorado
// carries per prefix. Networks without an entry fall back to their /24.
type netBlock struct {
	Prefix netip.Prefix
	Name   string
	Role   string
	Site   string
}

// topology holds the whole demo environment.
type topology struct {
	nets    []netBlock
	devices []device
	byAddr  map[string]device
	byGroup map[string][]device
	byName  map[string]netBlock
}

// pools are the address pools the conversation templates refer to.
type pools struct {
	dcs        []string
	servers    []string
	fileSrv    []string
	sqlSrv     []string
	appSrv     []string
	edgeSrv    []string
	mailSrv    []string
	monSrv     []string
	backupSrv  []string
	proxy      []string
	revProxy   []string
	vpn        []string
	office     []string
	admins     []string
	workshop   []string
	allClients []string
	cams       []string
	nvr        []string
	mgmt       []string
	extCDN     []string
	extCloud   []string
	extDNS     []string
	extRemote  []string
}

// buildTopology describes a small company network: named networks for
// servers, clients, DMZ and IoT across two sites, one unnamed management
// network, and a handful of external addresses.
func buildTopology() (*topology, pools) {
	t := &topology{
		byAddr:  map[string]device{},
		byGroup: map[string][]device{},
		byName:  map[string]netBlock{},
	}
	named := []netBlock{
		{netip.MustParsePrefix("10.20.10.0/24"), "Server-DC", "servers", "HQ"},
		{netip.MustParsePrefix("10.20.11.0/24"), "Server-Edge", "servers", "HQ"},
		{netip.MustParsePrefix("10.20.20.0/24"), "Clients-Office", "clients", "HQ"},
		{netip.MustParsePrefix("10.20.30.0/24"), "DMZ", "dmz", "HQ"},
		{netip.MustParsePrefix("10.20.21.0/24"), "Clients-Workshop", "clients", "Workshop"},
		{netip.MustParsePrefix("10.20.40.0/24"), "IoT", "iot", "Workshop"},
		// 10.20.50.0/24 is deliberately left out of the list: it shows what
		// happens when Akvorado has no entry for a network.
	}
	for _, n := range named {
		t.nets = append(t.nets, n)
		t.byName[n.Name] = n
	}

	var p pools

	add := func(addr, name string) string {
		d := device{Addr: addr, Name: name, Group: t.groupOf(addr)}
		t.devices = append(t.devices, d)
		t.byAddr[addr] = d
		t.byGroup[d.Group] = append(t.byGroup[d.Group], d)
		return addr
	}

	// Server zone
	p.dcs = []string{add("10.20.10.10", "dc01"), add("10.20.10.11", "dc02")}
	p.fileSrv = []string{add("10.20.10.20", "file01")}
	p.sqlSrv = []string{add("10.20.10.25", "sql01")}
	p.appSrv = []string{add("10.20.10.30", "app01"), add("10.20.10.31", "app02")}
	p.mailSrv = []string{add("10.20.10.35", "mail01")}
	p.monSrv = []string{add("10.20.10.40", "mon01")}
	p.backupSrv = []string{add("10.20.10.45", "backup01")}
	// A second network with the same role at the same site - without it the
	// role bubbles would all hold a single member and get dropped again.
	p.edgeSrv = []string{add("10.20.11.10", "cache01"), add("10.20.11.11", "edge01")}
	p.servers = concat(p.dcs, p.fileSrv, p.sqlSrv, p.appSrv, p.mailSrv, p.backupSrv, p.edgeSrv)

	// DMZ
	p.proxy = []string{add("10.20.30.10", "proxy01")}
	p.revProxy = []string{add("10.20.30.11", "rp01")}
	p.vpn = []string{add("10.20.30.12", "vpn01")}

	// Office clients
	for i := 11; i <= 55; i++ {
		p.office = append(p.office, add(fmt.Sprintf("10.20.20.%d", i), fmt.Sprintf("pc-office-%02d", i-10)))
	}
	p.admins = []string{p.office[0], p.office[1], p.office[2]}

	// Workshop clients
	for i := 11; i <= 28; i++ {
		p.workshop = append(p.workshop, add(fmt.Sprintf("10.20.21.%d", i), fmt.Sprintf("pc-shop-%02d", i-10)))
	}
	p.allClients = concat(p.office, p.workshop)

	// IoT: cameras feeding one recorder
	p.nvr = []string{add("10.20.40.10", "nvr01")}
	for i := 50; i <= 71; i++ {
		p.cams = append(p.cams, add(fmt.Sprintf("10.20.40.%d", i), fmt.Sprintf("cam-%02d", i-49)))
	}

	// Unnamed management network: the group name becomes 10.20.50.0/24
	for i := 2; i <= 9; i++ {
		p.mgmt = append(p.mgmt, add(fmt.Sprintf("10.20.50.%d", i), fmt.Sprintf("sw-%02d", i-1)))
	}
	for i := 20; i <= 27; i++ {
		p.mgmt = append(p.mgmt, add(fmt.Sprintf("10.20.50.%d", i), fmt.Sprintf("ipmi-%02d", i-19)))
	}

	// External addresses - also unnamed, so /24 groups.
	p.extDNS = []string{add("192.0.2.53", ""), add("203.0.113.53", "")}
	p.extCDN = []string{add("203.0.113.47", ""), add("203.0.113.48", "")}
	p.extCloud = []string{add("203.0.113.20", ""), add("203.0.113.44", ""), add("203.0.113.140", "")}
	for i := 21; i <= 24; i++ {
		p.extRemote = append(p.extRemote, add(fmt.Sprintf("198.51.100.%d", i), ""))
	}

	for g := range t.byGroup {
		sort.Slice(t.byGroup[g], func(i, j int) bool { return t.byGroup[g][i].Addr < t.byGroup[g][j].Addr })
	}
	return t, p
}

// groupOf returns the network name of an address, or its /24.
func (t *topology) groupOf(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	for _, n := range t.nets {
		if n.Prefix.Contains(a) {
			return n.Name
		}
	}
	return autoGroup(a)
}

// block returns the network entry behind a group name, if there is one.
func (t *topology) block(group string) (netBlock, bool) {
	n, ok := t.byName[group]
	return n, ok
}

// named reports whether the group name came from the network list.
func (t *topology) named(group string) bool {
	_, ok := t.byName[group]
	return ok
}

// lookup returns the device behind an address.
func (t *topology) lookup(addr string) device {
	if d, ok := t.byAddr[addr]; ok {
		return d
	}
	return device{Addr: addr, Group: t.groupOf(addr)}
}

func autoGroup(a netip.Addr) string {
	bits := 24
	if !a.Is4() {
		bits = 64
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return a.String()
	}
	return p.String()
}

func concat(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}
