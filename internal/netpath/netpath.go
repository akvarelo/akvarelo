// Package netpath tells where a network terminates (its gateway) and, from
// that, which way a flow between two addresses takes: switched inside one
// subnet, routed by the core without firewall rules, through the firewall, or
// out to the internet.
package netpath

import (
	"fmt"
	"net/netip"
	"sort"
	"sync/atomic"

	"github.com/akvarelo/akvarelo/internal/flow"
)

// Gateways a network can terminate on.
const (
	GwFirewall = "fw"
	GwCore     = "core"
	GwExternal = "ext"
)

// Paths a flow can take.
const (
	// Local: both ends in one subnet (switched, never routed), or link-local,
	// multicast and broadcast traffic that no router forwards.
	Local = "local"
	// Core: routed by the core switch, no firewall rule applies.
	Core = "core"
	// Firewall: at least one end terminates on the firewall, so its rules apply.
	Firewall = "fw"
	// Internet: one end outside the private address space.
	Internet = "internet"
)

// Paths lists the path values, for the UI.
var Paths = []string{Local, Core, Firewall, Internet}

type entry struct {
	prefix netip.Prefix
	gw     string
}

// Classifier maps addresses to gateways. A nil Classifier knows nothing: it
// returns empty strings, so a graph without the configuration stays uncoloured
// instead of calling every internal flow "core".
type Classifier struct {
	nets []entry // most specific first
}

// New builds a classifier. Prefixes listed under core win over the same
// prefix under firewall, so a manual override beats an imported list.
func New(firewall, core []netip.Prefix) *Classifier {
	seen := map[netip.Prefix]int{}
	c := &Classifier{}
	add := func(p netip.Prefix, gw string) {
		p = p.Masked()
		if i, ok := seen[p]; ok {
			c.nets[i].gw = gw
			return
		}
		seen[p] = len(c.nets)
		c.nets = append(c.nets, entry{p, gw})
	}
	for _, p := range firewall {
		add(p, GwFirewall)
	}
	for _, p := range core {
		add(p, GwCore)
	}
	sort.SliceStable(c.nets, func(i, j int) bool { return c.nets[i].prefix.Bits() > c.nets[j].prefix.Bits() })
	return c
}

// Networks returns how many prefixes the classifier knows.
func (c *Classifier) Networks() int {
	if c == nil {
		return 0
	}
	return len(c.nets)
}

func notRouted(a netip.Addr) bool {
	return a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() ||
		a.IsUnspecified() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// lookup returns the gateway and the most specific known prefix of addr. The
// prefix is invalid for internal addresses no list covers: they default to
// the core.
func (c *Classifier) lookup(addr string) (string, netip.Prefix) {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return "", netip.Prefix{}
	}
	a = a.Unmap()
	if notRouted(a) {
		return "", netip.Prefix{}
	}
	if !flow.IsInternal(a.String()) {
		return GwExternal, netip.Prefix{}
	}
	for _, e := range c.nets {
		if e.prefix.Contains(a) {
			return e.gw, e.prefix
		}
	}
	return GwCore, netip.Prefix{}
}

// Gateway returns where addr terminates: fw, core or ext. Empty for
// addresses no router forwards, and for a nil classifier.
func (c *Classifier) Gateway(addr string) string {
	if c == nil {
		return ""
	}
	gw, _ := c.lookup(addr)
	return gw
}

// Path returns the way a flow from src to dst takes. Empty for a nil
// classifier.
func (c *Classifier) Path(src, dst string) string {
	if c == nil {
		return ""
	}
	gs, ps := c.lookup(src)
	gd, pd := c.lookup(dst)
	switch {
	case gs == "" || gd == "":
		return Local
	case gs == GwExternal || gd == GwExternal:
		return Internet
	case ps.IsValid() && ps == pd:
		return Local
	case gs == GwFirewall || gd == GwFirewall:
		return Firewall
	}
	return Core
}

// ParsePrefixes parses CIDR strings; a bare address counts as a host route.
func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				return nil, fmt.Errorf("netpath: %q is no prefix", s)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		out = append(out, p)
	}
	return out, nil
}

// Live holds a classifier that can be replaced while flows are being
// classified, e.g. when the network list changes. A nil Live, or one holding
// nil, classifies nothing.
type Live struct {
	p atomic.Pointer[Classifier]
}

// Set replaces the classifier.
func (l *Live) Set(c *Classifier) { l.p.Store(c) }

func (l *Live) get() *Classifier {
	if l == nil {
		return nil
	}
	return l.p.Load()
}

// Gateway is Classifier.Gateway of the current classifier.
func (l *Live) Gateway(addr string) string { return l.get().Gateway(addr) }

// Path is Classifier.Path of the current classifier.
func (l *Live) Path(src, dst string) string { return l.get().Path(src, dst) }
