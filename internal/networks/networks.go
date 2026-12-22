// Package networks keeps the network list (networks.yaml): one entry per
// prefix with name, role, site and the gateway the network ends on. It is
// edited in the web UI and drives the path classification; on the
// appliance the same file also feeds Akvorado's network attributes.
package networks

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
)

// GatewayCore marks networks routed by the core switch; any other gateway
// value names a firewall.
const GatewayCore = "core"

// Network is one entry of the list.
type Network struct {
	Prefix  netip.Prefix `yaml:"prefix" json:"prefix"`
	Name    string       `yaml:"name" json:"name"`
	Role    string       `yaml:"role,omitempty" json:"role,omitempty"`
	Site    string       `yaml:"site,omitempty" json:"site,omitempty"`
	Gateway string       `yaml:"gateway,omitempty" json:"gateway,omitempty"`
}

// Load reads the list. A missing file is an empty list.
func Load(path string) ([]Network, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Network
	if err := yaml.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return list, Validate(list)
}

// Validate checks prefixes and names and refuses duplicates.
func Validate(list []Network) error {
	seen := map[netip.Prefix]bool{}
	for i, n := range list {
		if !n.Prefix.IsValid() {
			return fmt.Errorf("network %d: prefix missing", i+1)
		}
		if n.Prefix != n.Prefix.Masked() {
			return fmt.Errorf("network %s: host bits set, use %s", n.Prefix, n.Prefix.Masked())
		}
		if n.Name == "" {
			return fmt.Errorf("network %s: name missing", n.Prefix)
		}
		if seen[n.Prefix] {
			return fmt.Errorf("network %s listed twice", n.Prefix)
		}
		seen[n.Prefix] = true
	}
	return nil
}

// Classifier builds the path classifier from the gateways. Without any
// gateway set it returns nil, which leaves the graph uncoloured.
func Classifier(list []Network) *netpath.Classifier {
	var fw, core []netip.Prefix
	for _, n := range list {
		switch n.Gateway {
		case "":
		case GatewayCore:
			core = append(core, n.Prefix)
		default:
			fw = append(fw, n.Prefix)
		}
	}
	if len(fw) == 0 && len(core) == 0 {
		return nil
	}
	return netpath.New(fw, core)
}

// Live holds the current list for lookups while it may be replaced. A nil
// Live, or an empty one, finds nothing.
type Live struct {
	p atomic.Pointer[[]Network] // most specific prefix first
}

// Set replaces the list.
func (l *Live) Set(list []Network) {
	sorted := append([]Network(nil), list...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Prefix.Bits() > sorted[j].Prefix.Bits() })
	l.p.Store(&sorted)
}

// List returns the current list, most specific first.
func (l *Live) List() []Network {
	if l == nil {
		return nil
	}
	if list := l.p.Load(); list != nil {
		return *list
	}
	return nil
}

// Lookup returns the most specific network containing addr.
func (l *Live) Lookup(addr string) (Network, bool) {
	if l == nil {
		return Network{}, false
	}
	list := l.p.Load()
	if list == nil {
		return Network{}, false
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return Network{}, false
	}
	a = a.Unmap()
	for _, n := range *list {
		if n.Prefix.Contains(a) {
			return n, true
		}
	}
	return Network{}, false
}

// Unlisted is a /24 (IPv4) of private address space that carried traffic but
// is covered by no network in the list.
type Unlisted struct {
	Prefix   netip.Prefix `json:"prefix"`
	Devices  int          `json:"devices"`
	Bytes    uint64       `json:"bytes"`
	LastSeen time.Time    `json:"last_seen"`
	Sample   []string     `json:"sample"` // a few of the addresses
}

// Undocumented lists the RFC 1918 /24s seen in the conversations that no
// network covers, busiest first.
func Undocumented(convs []flow.Conversation, list []Network) []Unlisted {
	covered := func(a netip.Addr) bool {
		for _, n := range list {
			if n.Prefix.Contains(a) {
				return true
			}
		}
		return false
	}
	type acc struct {
		u     Unlisted
		addrs map[string]bool
	}
	by := map[netip.Prefix]*acc{}
	note := func(addr string, bytes uint64, last time.Time) {
		a, err := netip.ParseAddr(addr)
		if err != nil {
			return
		}
		a = a.Unmap()
		if !a.Is4() || !a.IsPrivate() || covered(a) {
			return
		}
		p, _ := a.Prefix(24)
		x := by[p]
		if x == nil {
			x = &acc{u: Unlisted{Prefix: p}, addrs: map[string]bool{}}
			by[p] = x
		}
		x.addrs[a.String()] = true
		x.u.Bytes += bytes
		if last.After(x.u.LastSeen) {
			x.u.LastSeen = last
		}
	}
	for _, c := range convs {
		note(c.SrcAddr, c.Bytes, c.LastSeen)
		note(c.DstAddr, c.Bytes, c.LastSeen)
	}
	out := make([]Unlisted, 0, len(by))
	for _, x := range by {
		x.u.Devices = len(x.addrs)
		for a := range x.addrs {
			x.u.Sample = append(x.u.Sample, a)
		}
		sort.Slice(x.u.Sample, func(i, j int) bool {
			return netip.MustParseAddr(x.u.Sample[i]).Less(netip.MustParseAddr(x.u.Sample[j]))
		})
		if len(x.u.Sample) > 5 {
			x.u.Sample = x.u.Sample[:5]
		}
		out = append(out, x.u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Prefix.Addr().Less(out[j].Prefix.Addr())
	})
	return out
}

// File keeps the list from a networks.yaml current: the file is read again
// when its modification time changes (another program may write it too).
type File struct {
	path     string
	onChange func([]Network)
	log      func(error)

	mu   sync.Mutex
	list []Network
	mod  time.Time
}

// Watch loads path and then checks it every interval in the background.
// onChange runs after every successful (re)load, also the first one; a
// broken file keeps the previous list and is reported through log.
func Watch(path string, interval time.Duration, onChange func([]Network), log func(error)) (*File, error) {
	f := &File{path: path, onChange: onChange, log: log}
	if err := f.refresh(); err != nil {
		return nil, err
	}
	go func() {
		for range time.Tick(interval) {
			if err := f.refresh(); err != nil && f.log != nil {
				f.log(err)
			}
		}
	}()
	return f, nil
}

// List returns the current list.
func (f *File) List() []Network {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.list
}

func (f *File) refresh() error {
	var mod time.Time
	if st, err := os.Stat(f.path); err == nil {
		mod = st.ModTime()
	}
	f.mu.Lock()
	same := mod.Equal(f.mod) && !f.mod.IsZero()
	f.mu.Unlock()
	if same {
		return nil
	}
	list, err := Load(f.path)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.list, f.mod = list, mod
	f.mu.Unlock()
	if f.onChange != nil {
		f.onChange(list)
	}
	return nil
}

// Save validates and writes the list, then loads it at once.
func (f *File) Save(list []Network) error {
	if err := Validate(list); err != nil {
		return err
	}
	if list == nil {
		list = []Network{}
	}
	b, err := yaml.Marshal(list)
	if err != nil {
		return err
	}
	// Atomic: a reader never sees half a file.
	tmp := f.path + ".new"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, f.path); err != nil {
		return err
	}
	return f.refresh()
}
