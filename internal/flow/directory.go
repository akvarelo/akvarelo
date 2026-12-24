package flow

import (
	"sort"
	"strings"
	"sync/atomic"
)

// DeviceEntry is what a user entered about one device: a name that wins over
// reverse DNS, and further addresses of the same device. Flows from or to an
// extra address count as the device's main address.
type DeviceEntry struct {
	Addr  string   `json:"addr"`
	Name  string   `json:"name,omitempty"`
	Extra []string `json:"extra,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// DeviceService names one port of one device, for services on ports the
// service table cannot know (a SQL Server instance on a dynamic port). It
// wins over the service table, and tells which end of a flow is the server.
type DeviceService struct {
	Addr  string `json:"addr"`
	Proto string `json:"proto"` // tcp or udp
	Port  uint16 `json:"port"`
	Name  string `json:"name"`
}

// Directory answers name, address and service questions from what users
// entered about devices. It is safe for concurrent use; a nil Directory
// knows nothing.
type Directory struct {
	v atomic.Pointer[dirSnap]
}

type dirSnap struct {
	names    map[string]string     // main address -> name
	main     map[string]string     // extra address -> main address
	services map[serviceKey]string // by main address
}

type serviceKey struct {
	addr  string
	proto string
	port  uint16
}

// Set replaces all entries.
func (d *Directory) Set(entries []DeviceEntry, services ...DeviceService) {
	s := &dirSnap{names: map[string]string{}, main: map[string]string{}, services: map[serviceKey]string{}}
	for _, e := range entries {
		if e.Name != "" {
			s.names[e.Addr] = e.Name
		}
		for _, x := range e.Extra {
			if x != e.Addr {
				s.main[x] = e.Addr
			}
		}
	}
	for _, v := range services {
		addr := v.Addr
		if m, ok := s.main[addr]; ok {
			addr = m
		}
		s.services[serviceKey{addr, v.Proto, v.Port}] = v.Name
	}
	d.v.Store(s)
}

// Service returns the name entered for a port of the device addr belongs to.
func (d *Directory) Service(addr, proto string, port uint16) (string, bool) {
	if d == nil {
		return "", false
	}
	s := d.v.Load()
	if s == nil || len(s.services) == 0 {
		return "", false
	}
	if m, ok := s.main[addr]; ok {
		addr = m
	}
	n, ok := s.services[serviceKey{addr, proto, port}]
	return n, ok
}

// Services returns every named port, once per address of its device, in a
// stable order.
func (d *Directory) Services() []DeviceService {
	if d == nil {
		return nil
	}
	s := d.v.Load()
	if s == nil {
		return nil
	}
	var out []DeviceService
	for k, name := range s.services {
		out = append(out, DeviceService{Addr: k.addr, Proto: k.proto, Port: k.port, Name: name})
		for x, m := range s.main {
			if m == k.addr {
				out = append(out, DeviceService{Addr: x, Proto: k.proto, Port: k.port, Name: name})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Addr != b.Addr {
			return a.Addr < b.Addr
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		return a.Proto < b.Proto
	})
	return out
}

// Name returns the entered name of addr (main or extra address).
func (d *Directory) Name(addr string) (string, bool) {
	if d == nil {
		return "", false
	}
	s := d.v.Load()
	if s == nil {
		return "", false
	}
	if m, ok := s.main[addr]; ok {
		addr = m
	}
	n, ok := s.names[addr]
	return n, ok
}

// Find returns the addresses (main and extra) of the devices whose entered
// name contains needle (lower case).
func (d *Directory) Find(needle string) []string {
	if d == nil {
		return nil
	}
	s := d.v.Load()
	if s == nil {
		return nil
	}
	var out []string
	for addr, name := range s.names {
		if strings.Contains(strings.ToLower(name), needle) {
			out = append(out, addr)
			for x, m := range s.main {
				if m == addr {
					out = append(out, x)
				}
			}
		}
	}
	return out
}

// Addresses returns addr with the extra addresses of its device.
func (d *Directory) Addresses(addr string) []string {
	out := []string{addr}
	if d == nil {
		return out
	}
	s := d.v.Load()
	if s == nil {
		return out
	}
	main := addr
	if m, ok := s.main[addr]; ok {
		main = m
		out = append(out, m)
	}
	for x, m := range s.main {
		if m == main && x != addr {
			out = append(out, x)
		}
	}
	return out
}

// Main returns the main address of the device addr belongs to; addr itself
// when it is not an extra address.
func (d *Directory) Main(addr string) string {
	if d == nil {
		return addr
	}
	if s := d.v.Load(); s != nil {
		if m, ok := s.main[addr]; ok {
			return m
		}
	}
	return addr
}
