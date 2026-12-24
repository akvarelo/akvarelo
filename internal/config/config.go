// Package config reads Akvarelo's YAML configuration.
package config

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the whole content of the configuration file.
type Config struct {
	Listen     string           `yaml:"listen"`
	ClickHouse ClickHouseConfig `yaml:"clickhouse"`
	Graph      GraphConfig      `yaml:"graph"`
	Services   map[int]string   `yaml:"services"`
}

// ClickHouseConfig describes the access to the flow database, over
// ClickHouse's HTTP interface. The graph only reads. Ignored in demo mode.
type ClickHouseConfig struct {
	Addr     string        `yaml:"addr"`
	Database string        `yaml:"database"`
	Username string        `yaml:"username"`
	Password string        `yaml:"password"`
	Table    string        `yaml:"table"`
	Timeout  time.Duration `yaml:"timeout"`
	// Rollup is an optional table of hourly sums with the columns of Table
	// plus Flows (the number of flows summed up). Windows of RollupAfter
	// and longer read it instead of the raw flows; empty or missing: always
	// the raw flows.
	Rollup      string        `yaml:"rollup"`
	RollupAfter time.Duration `yaml:"rollup_after"`
	// ReverseDNS names devices from PTR records: "private" (default, only
	// RFC 1918 and other internal addresses), "all" or "off".
	ReverseDNS string `yaml:"reverse_dns"`
}

// GraphConfig controls how the graph is assembled and how large it may get.
type GraphConfig struct {
	DefaultWindow time.Duration `yaml:"default_window"`
	MaxWindow     time.Duration `yaml:"max_window"`
	MaxEdges      int           `yaml:"max_edges"`
	MaxNodes      int           `yaml:"max_nodes"`
	// MaxRows caps the flow table and the CSV export.
	MaxRows int `yaml:"max_rows"`
	// Rings groups the graph into concentric rings: "scope" puts private
	// address space inside and the internet outside, "off" leaves placement to
	// the layout.
	Rings string `yaml:"rings"`
	// Clusters draws bubbles inside the internal ring, one per network
	// attribute: "site", "role", "site-role" (roles nested in sites) or
	// "none".
	Clusters string `yaml:"clusters"`
	// RoleMinPeers: from this many distinct peers on a fixed port onwards a
	// device counts as a server.
	RoleMinPeers int `yaml:"role_min_peers"`
	// RoleMaxPort: ports above this only count as a server service when they
	// appear in the services table.
	RoleMaxPort int `yaml:"role_max_port"`
}

// DefaultServices is the built-in port-to-service table. A services section
// in the YAML file adds to it or overrides individual entries.
var DefaultServices = map[int]string{
	22:    "SSH",
	25:    "SMTP",
	53:    "DNS",
	67:    "DHCP",
	80:    "HTTP",
	88:    "Kerberos",
	123:   "NTP",
	135:   "RPC",
	139:   "NetBIOS",
	143:   "IMAP",
	161:   "SNMP",
	389:   "LDAP",
	443:   "HTTPS",
	445:   "SMB",
	465:   "SMTPS",
	514:   "Syslog",
	554:   "RTSP",
	587:   "Submission",
	636:   "LDAPS",
	993:   "IMAPS",
	1433:  "MSSQL",
	1514:  "Syslog",
	3128:  "Proxy",
	3268:  "GC-LDAP",
	3306:  "MySQL",
	3389:  "RDP",
	4789:  "VXLAN",
	5432:  "PostgreSQL",
	5900:  "VNC",
	5985:  "WinRM",
	5986:  "WinRM-TLS",
	6443:  "Kubernetes",
	8006:  "Proxmox",
	8080:  "HTTP-alt",
	8443:  "HTTPS-alt",
	9090:  "Prometheus",
	9100:  "node-exporter",
	11211: "memcached",
	27017: "MongoDB",
	51820: "WireGuard",
}

// Default returns a usable configuration without any file.
func Default() Config {
	services := make(map[int]string, len(DefaultServices))
	for port, name := range DefaultServices {
		services[port] = name
	}
	return Config{
		Listen: ":8080",
		ClickHouse: ClickHouseConfig{
			Addr:        "127.0.0.1:8123",
			Database:    "default",
			Username:    "default",
			Table:       "flows",
			Timeout:     30 * time.Second,
			RollupAfter: 6 * time.Hour,
			ReverseDNS:  "private",
		},
		Graph: GraphConfig{
			DefaultWindow: time.Hour,
			MaxWindow:     14 * 24 * time.Hour,
			MaxEdges:      1500,
			MaxNodes:      800,
			MaxRows:       5000,
			Rings:         "scope",
			Clusters:      "site",
			RoleMinPeers:  3,
			RoleMaxPort:   1024,
		},
		Services: services,
	}
}

// Load reads the configuration file. An empty path yields the defaults.
func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("reading config: %w", err)
	}

	// Load into a copy without preset services so YAML entries extend the
	// defaults instead of replacing the whole table.
	var file Config
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return cfg, fmt.Errorf("parsing config: %w", err)
	}
	for port, name := range file.Services {
		cfg.Services[port] = name
	}
	file.Services = cfg.Services
	merge(&cfg, file)
	return cfg, nil
}

// merge copies every field set in file over to cfg.
func merge(cfg *Config, file Config) {
	if file.Listen != "" {
		cfg.Listen = file.Listen
	}
	if file.ClickHouse.Addr != "" {
		cfg.ClickHouse.Addr = file.ClickHouse.Addr
	}
	if file.ClickHouse.Database != "" {
		cfg.ClickHouse.Database = file.ClickHouse.Database
	}
	if file.ClickHouse.Username != "" {
		cfg.ClickHouse.Username = file.ClickHouse.Username
	}
	if file.ClickHouse.Password != "" {
		cfg.ClickHouse.Password = file.ClickHouse.Password
	}
	if file.ClickHouse.Table != "" {
		cfg.ClickHouse.Table = file.ClickHouse.Table
	}
	if file.ClickHouse.Timeout > 0 {
		cfg.ClickHouse.Timeout = file.ClickHouse.Timeout
	}
	if file.ClickHouse.Rollup != "" {
		cfg.ClickHouse.Rollup = file.ClickHouse.Rollup
	}
	if file.ClickHouse.RollupAfter > 0 {
		cfg.ClickHouse.RollupAfter = file.ClickHouse.RollupAfter
	}
	if file.ClickHouse.ReverseDNS != "" {
		cfg.ClickHouse.ReverseDNS = file.ClickHouse.ReverseDNS
	}
	if file.Graph.DefaultWindow > 0 {
		cfg.Graph.DefaultWindow = file.Graph.DefaultWindow
	}
	if file.Graph.MaxWindow > 0 {
		cfg.Graph.MaxWindow = file.Graph.MaxWindow
	}
	if file.Graph.MaxEdges > 0 {
		cfg.Graph.MaxEdges = file.Graph.MaxEdges
	}
	if file.Graph.MaxNodes > 0 {
		cfg.Graph.MaxNodes = file.Graph.MaxNodes
	}
	if file.Graph.MaxRows > 0 {
		cfg.Graph.MaxRows = file.Graph.MaxRows
	}
	if file.Graph.Rings != "" {
		cfg.Graph.Rings = file.Graph.Rings
	}
	if file.Graph.Clusters != "" {
		cfg.Graph.Clusters = file.Graph.Clusters
	}
	if file.Graph.RoleMinPeers > 0 {
		cfg.Graph.RoleMinPeers = file.Graph.RoleMinPeers
	}
	if file.Graph.RoleMaxPort > 0 {
		cfg.Graph.RoleMaxPort = file.Graph.RoleMaxPort
	}
	cfg.Services = file.Services
}
