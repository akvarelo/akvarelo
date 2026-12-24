// Package flow holds Akvarelo's core types: the query, aggregated flow edges
// and the Store interface, which the demo store and the ClickHouse store
// implement on top of Reader.
package flow

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/akvarelo/akvarelo/internal/filter"
)

// Direction restricts which side of an edge the search term must match.
type Direction string

const (
	DirAny Direction = "any"
	DirSrc Direction = "src"
	DirDst Direction = "dst"
)

// ParseDirection reads a direction from a query parameter. Empty or unknown
// yields DirAny.
func ParseDirection(s string) Direction {
	switch Direction(s) {
	case DirSrc:
		return DirSrc
	case DirDst:
		return DirDst
	default:
		return DirAny
	}
}

// NodeKind separates group nodes from individual devices.
type NodeKind string

const (
	KindGroup  NodeKind = "group"
	KindDevice NodeKind = "device"
	// KindCluster is a synthetic bubble grouping several networks by site or
	// role. It carries no traffic of its own.
	KindCluster NodeKind = "cluster"
)

// NodeKey identifies an endpoint at the resolution the query asked for:
// collapsed groups yield KindGroup, expanded groups yield one KindDevice per
// address.
type NodeKey struct {
	Kind  NodeKind
	Group string // network name, /24 as a fallback
	Addr  string // only set for KindDevice
}

// ID is the stable node identifier used by the API and Cytoscape.
func (k NodeKey) ID() string {
	if k.Kind == KindDevice {
		return "dev:" + k.Addr
	}
	return "grp:" + k.Group
}

// GroupID is the id of the group node this key belongs to.
func (k NodeKey) GroupID() string {
	return "grp:" + k.Group
}

// Query describes the time window, resolution and filters of a graph request.
type Query struct {
	From, To time.Time
	Expanded map[string]bool // groups resolved down to device level
	// Toggled holds the site/role bubbles (cluster node ids) whose state
	// differs from the default: outermost bubbles start collapsed, inner
	// ones open; with a search or filter every bubble starts open.
	Toggled map[string]bool
	// Addresses keeps every address apart, also those End.Provider sums up.
	Addresses bool
	Search    string // IP, prefix, device or group name
	Direction Direction
	Port      uint16 // 0 = every port
	Service   string // service name as shown, any case; "" = every service
	// Filter is the parsed advanced expression, nil when none was given. It
	// applies on top of the simple fields above.
	Filter filter.Expr
}

// IsExpanded reports whether a group should be resolved to device level.
func (q Query) IsExpanded(group string) bool {
	return q.Expanded[group]
}

// Validate normalises the query and rejects unusable time windows.
func (q *Query) Validate() error {
	if q.Expanded == nil {
		q.Expanded = map[string]bool{}
	}
	if q.Direction == "" {
		q.Direction = DirAny
	}
	if q.To.IsZero() {
		q.To = time.Now()
	}
	if q.From.IsZero() {
		q.From = q.To.Add(-time.Hour)
	}
	if !q.From.Before(q.To) {
		return fmt.Errorf("empty time window: from=%s to=%s", q.From, q.To)
	}
	return nil
}

// Agg is an aggregated edge between two endpoints on one port. Reader
// sums them up from the window's records.
type Agg struct {
	Src   NodeKey
	Dst   NodeKey
	Port  uint16
	Proto string
	// Service is the name of the service (see Reader.service); Named is set
	// when a user entered it for this device.
	Service string
	Named   bool
	// Path is the way the traffic takes (local, routed, firewall, internet), empty
	// when the store does not know where networks terminate.
	Path    string
	Bytes   uint64
	Packets uint64
	Flows   uint64
}

// DeviceInfo describes a single device seen during the time window.
type DeviceInfo struct {
	Addr  string
	Group string
	Name  string // optional hostname, if the source knows one
	// Addresses is how many addresses a provider stands for (End.Provider);
	// 0 for a device.
	Addresses int
}

// GroupInfo describes a group during the time window. Name, Role and Site
// are the attributes of the network list.
type GroupInfo struct {
	Name    string
	Devices int
	Auto    bool   // true when the name was derived from the /24
	Private bool   // true when the group sits in RFC 1918 space
	Role    string // network role, e.g. "servers", "clients"
	Site    string // network site, e.g. "HQ"
}

// PeerCount counts how many distinct peers a device served on one port.
// Counting always happens at address level, even when the peer currently sits
// inside a collapsed group - otherwise a server with 40 clients would look
// like one with two.
type PeerCount struct {
	Addr  string
	Port  uint16
	Proto string
	Peers int
	// Service and Named are as in Agg.
	Service string
	Named   bool
}

// Store is the data source behind Akvarelo; see Reader for the shared part
// of the implementations.
type Store interface {
	// Aggregate returns the graph's edges at the resolution the query asks
	// for.
	Aggregate(ctx context.Context, q Query) ([]Agg, error)
	// Groups returns every group that carried flows during the window.
	Groups(ctx context.Context, q Query) ([]GroupInfo, error)
	// Devices returns the devices of the given groups during the window,
	// sorted by group and address. One pass over the window for all groups:
	// every solo group counts as expanded, so there can be thousands.
	Devices(ctx context.Context, q Query, groups map[string]bool) ([]DeviceInfo, error)
	// ServicePeers returns, per device of the expanded groups and per port,
	// the number of distinct peers - the input to the role heuristic.
	ServicePeers(ctx context.Context, q Query) ([]PeerCount, error)
	// GroupsWithDevice returns the groups in which the search term matches an
	// individual device (address or name), not merely the group name. The
	// builder expands those automatically.
	GroupsWithDevice(ctx context.Context, q Query) ([]string, error)
	// Ping checks the connection to the data source.
	Ping(ctx context.Context) error
	Close() error
}

// IsInternal reports whether an address is private (RFC 1918, ULA, loopback,
// link-local) or local-only (multicast, broadcast, unspecified).
// The UI puts internal nodes in the inner ring and everything else outside.
func IsInternal(addr string) bool {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	a = a.Unmap()
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() ||
		a.IsUnspecified() || a == broadcast4
}

var broadcast4 = netip.AddrFrom4([4]byte{255, 255, 255, 255})

// SpecialGroup names addresses that never leave the local segment and belong
// to no network: "Multicast", "Broadcast" and "Unassigned" (0.0.0.0 or ::, a
// DHCP client without an address). Empty for every other address.
func SpecialGroup(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return ""
	}
	a = a.Unmap()
	switch {
	case a.IsUnspecified():
		return "Unassigned"
	case a == broadcast4:
		return "Broadcast"
	case a.IsMulticast():
		return "Multicast"
	}
	return ""
}

// AutoGroup derives a replacement group name from an address: /24 for IPv4,
// /64 for IPv6. Used when no network name is known.
func AutoGroup(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	if a.Is4() {
		p, err := a.Prefix(24)
		if err != nil {
			return addr
		}
		return p.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

// Conversation is one device-level relation over the whole window: who
// talked to whom on which server port, how much and when. It is the input to
// the list of undocumented networks.
type Conversation struct {
	SrcAddr   string
	SrcName   string
	SrcGroup  string
	SrcSite   string
	SrcRole   string
	DstAddr   string
	DstName   string
	DstGroup  string
	DstSite   string
	DstRole   string
	Port      uint16
	Proto     string
	Bytes     uint64
	Flows     uint64
	FirstSeen time.Time
	LastSeen  time.Time
}

// ConversationSource is implemented by stores that can list conversations.
// It is separate from Store so the graph code and its test doubles do not
// have to care.
type ConversationSource interface {
	Conversations(ctx context.Context, q Query) ([]Conversation, error)
}

// ServiceCandidate is a high port of a device that several clients use, like
// a service nobody named yet.
type ServiceCandidate struct {
	Addr    string `json:"addr"`
	Name    string `json:"name"` // of the device
	Proto   string `json:"proto"`
	Port    uint16 `json:"port"`
	Clients int    `json:"clients"`
	Flows   uint64 `json:"flows"`
	Bytes   uint64 `json:"bytes"`
	// Guess is a likely service name and Reason why; both may be empty.
	Guess  string `json:"guess,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ServiceFinder is implemented by stores that can look for such ports.
type ServiceFinder interface {
	ServiceCandidates(ctx context.Context, since time.Duration) ([]ServiceCandidate, error)
}

// SeenExporter is an exporter that sent flows recently.
type SeenExporter struct {
	Addr  string    `json:"addr"`
	Name  string    `json:"name"` // as stored with the flows; the address when unnamed
	Flows uint64    `json:"flows"`
	Last  time.Time `json:"last"`
}

// ExporterSource is implemented by stores that know which exporters send.
type ExporterSource interface {
	SeenExporters(ctx context.Context, since time.Duration) ([]SeenExporter, error)
}
