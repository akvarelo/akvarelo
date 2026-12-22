package flow

import (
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

// Directory answers name and address questions from the device entries. It
// is safe for concurrent use; a nil Directory knows nothing.
type Directory struct {
	v atomic.Pointer[dirSnap]
}

type dirSnap struct {
	names map[string]string // main address -> name
	main  map[string]string // extra address -> main address
}

// Set replaces all entries.
func (d *Directory) Set(entries []DeviceEntry) {
	s := &dirSnap{names: map[string]string{}, main: map[string]string{}}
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
	d.v.Store(s)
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
