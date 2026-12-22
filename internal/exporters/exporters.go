// Package exporters keeps the list of flow exporters: the routers,
// firewalls and switches that send NetFlow, IPFIX or sFlow. Each gets a
// name (flows show its address otherwise) and, for exporters that do not
// send one (e.g. a vSphere vSwitch), a sampling rate.
//
// The list is a YAML file (exporters.yaml). Akvarelo edits it; on the
// appliance the agent turns it into the ClickHouse dictionary the collector
// uses when flows arrive.
package exporters

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"sort"
	"sync"

	"gopkg.in/yaml.v3"
)

// Exporter is one entry of the list.
type Exporter struct {
	Addr     netip.Addr `yaml:"addr" json:"addr"`
	Name     string     `yaml:"name" json:"name"`
	Sampling uint32     `yaml:"sampling,omitempty" json:"sampling,omitempty"`
}

// Validate checks addresses and names and that no address is listed twice.
func Validate(list []Exporter) error {
	seen := map[netip.Addr]bool{}
	for _, e := range list {
		if !e.Addr.IsValid() {
			return errors.New("exporter without address")
		}
		if e.Name == "" {
			return fmt.Errorf("exporter %s: name missing", e.Addr)
		}
		if seen[e.Addr] {
			return fmt.Errorf("exporter %s listed twice", e.Addr)
		}
		seen[e.Addr] = true
	}
	return nil
}

// File is the list on disk. It is read on every List, so a change by
// another program shows at once; the file is small.
type File struct {
	path string
	mu   sync.Mutex
}

// Open returns the file at path; a missing file is an empty list.
func Open(path string) *File { return &File{path: path} }

// List reads the file.
func (f *File) List() ([]Exporter, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return []Exporter{}, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Exporter
	if err := yaml.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", f.path, err)
	}
	if list == nil {
		list = []Exporter{}
	}
	return list, nil
}

// Save validates and writes the list atomically, sorted by address.
func (f *File) Save(list []Exporter) error {
	if err := Validate(list); err != nil {
		return err
	}
	if list == nil {
		list = []Exporter{}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Addr.Less(list[j].Addr) })
	b, err := yaml.Marshal(list)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	tmp := f.path + ".new"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}
