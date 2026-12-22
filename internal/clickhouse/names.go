package clickhouse

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
)

// Reverse DNS: Akvorado only stores addresses, so device names come from PTR
// records. Lookups never block a request: an unknown address is queued and
// answered from the cache on a later refresh.
const (
	nameTTL     = time.Hour
	missTTL     = 10 * time.Minute
	lookupWait  = 2 * time.Second
	nameWorkers = 8
	queueSize   = 4096
)

type nameEntry struct {
	name string
	at   time.Time
	ttl  time.Duration
}

type resolver struct {
	mode   string // "private", "all" or "off"
	lookup func(ctx context.Context, addr string) ([]string, error)

	mu      sync.Mutex
	cache   map[string]nameEntry
	pending map[string]bool
	queue   chan string
}

func newResolver(mode string) *resolver {
	if mode == "" {
		mode = "private"
	}
	r := &resolver{
		mode:    mode,
		lookup:  net.DefaultResolver.LookupAddr,
		cache:   map[string]nameEntry{},
		pending: map[string]bool{},
		queue:   make(chan string, queueSize),
	}
	if mode != "off" {
		for i := 0; i < nameWorkers; i++ {
			go r.work()
		}
	}
	return r
}

// wants reports whether an address should be looked up at all. Multicast,
// broadcast and unassigned addresses have no PTR worth asking for; public
// addresses only with mode "all", so nothing leaks to outside DNS by default.
func (r *resolver) wants(addr string) bool {
	switch {
	case r == nil || r.mode == "off":
		return false
	case flow.SpecialGroup(addr) != "":
		return false
	case r.mode == "all":
		return true
	default:
		return flow.IsInternal(addr)
	}
}

// name returns the cached name of addr, queueing a lookup when it is missing
// or stale. Empty means "not known (yet)".
func (r *resolver) name(addr string) string {
	if !r.wants(addr) {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.cache[addr]
	if ok && time.Since(e.at) < e.ttl {
		return e.name
	}
	if !r.pending[addr] {
		select {
		case r.queue <- addr:
			r.pending[addr] = true
		default: // queue full: try again on the next request
		}
	}
	return e.name // a stale name is better than none
}

// find returns the addresses whose cached name contains needle (lower
// case).
func (r *resolver) find(needle string) []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for addr, e := range r.cache {
		if e.name != "" && strings.Contains(strings.ToLower(e.name), needle) {
			out = append(out, addr)
		}
	}
	return out
}

// wantsForward reports whether a searched name may be looked up in DNS.
func (r *resolver) wantsForward() bool { return r != nil && r.mode != "off" }

func (r *resolver) work() {
	for addr := range r.queue {
		ctx, cancel := context.WithTimeout(context.Background(), lookupWait)
		names, err := r.lookup(ctx, addr)
		cancel()
		e := nameEntry{at: time.Now(), ttl: missTTL}
		if err == nil && len(names) > 0 {
			e.name = shortName(names[0])
			e.ttl = nameTTL
		}
		r.mu.Lock()
		if e.name == "" {
			e.name = r.cache[addr].name // keep an old name through a failed lookup
		}
		r.cache[addr] = e
		delete(r.pending, addr)
		r.mu.Unlock()
	}
}

// shortName turns "DC01.example.com." into "DC01".
func shortName(fqdn string) string {
	fqdn = strings.TrimSuffix(fqdn, ".")
	if i := strings.IndexByte(fqdn, '.'); i > 0 {
		return fqdn[:i]
	}
	return fqdn
}
