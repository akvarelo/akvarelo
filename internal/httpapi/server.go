// Package httpapi serves the HTTP interface and the frontend.
package httpapi

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/exporters"
	"github.com/akvarelo/akvarelo/internal/filter"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/networks"
	"github.com/akvarelo/akvarelo/internal/state"
)

// Server ties configuration, data source and frontend together.
type Server struct {
	cfg     config.Config
	store   flow.Store
	builder flow.Builder
	log     *slog.Logger
	version string
	mode    string
	mux     *http.ServeMux
	state   *state.DB
	dir     *flow.Directory
	// networks returns the current network list; nil means none.
	networks func() []networks.Network
	// saveNetworks replaces the list; nil: read-only.
	saveNetworks func([]networks.Network) error
	// exporters is the exporter list; nil: not managed here.
	exporters *exporters.File
	home      string
	logout    string
}

// Options controls how the server is assembled.
type Options struct {
	Config  config.Config
	Store   flow.Store
	Assets  fs.FS
	Logger  *slog.Logger
	Version string
	Mode    string // "demo" or "clickhouse"
	// State stores diagrams, objects and filter templates; nil turns those
	// endpoints off.
	State *state.DB
	// Dir receives the device entries from State; the stores read it.
	Dir *flow.Directory
	// Networks returns the current network list (networks.yaml).
	Networks func() []networks.Network
	// SaveNetworks replaces the list; nil keeps it read-only in the UI.
	SaveNetworks func([]networks.Network) error
	// Exporters is the exporter list (exporters.yaml); nil hides it.
	Exporters *exporters.File
	// Home is the URL of a launcher with all tools (the appliance's /),
	// shown as an apps icon in the header. Empty: none.
	Home string
	// Logout is the logout URL of the login proxy in front. Empty: none.
	Logout string
}

// New builds the server including its routes.
func New(opts Options) *Server {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	s := &Server{
		cfg:   opts.Config,
		store: opts.Store,
		builder: flow.Builder{
			Services:     opts.Config.Services,
			RoleMinPeers: opts.Config.Graph.RoleMinPeers,
			RoleMaxPort:  opts.Config.Graph.RoleMaxPort,
			MaxEdges:     opts.Config.Graph.MaxEdges,
			MaxNodes:     opts.Config.Graph.MaxNodes,
			Rings:        opts.Config.Graph.Rings,
			Clusters:     opts.Config.Graph.Clusters,
		},
		log:          log,
		version:      opts.Version,
		mode:         opts.Mode,
		mux:          http.NewServeMux(),
		state:        opts.State,
		dir:          opts.Dir,
		networks:     opts.Networks,
		saveNetworks: opts.SaveNetworks,
		exporters:    opts.Exporters,
		home:         opts.Home,
		logout:       opts.Logout,
	}

	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/graph", s.handleGraph)
	s.mux.HandleFunc("GET /api/group/{name}", s.handleGroup)
	// The service table for the filter dropdown and the aggregated flow table
	// below the graph, with its CSV export.
	s.mux.HandleFunc("GET /api/services", s.handleServices)
	s.mux.HandleFunc("GET /api/flows", s.handleFlows)
	s.mux.HandleFunc("GET /api/flows.csv", s.handleFlowsCSV)
	s.mux.HandleFunc("GET /api/filter/fields", s.handleFilterFields)
	s.routeState()
	s.routeInventory()
	if err := s.LoadDevices(context.Background()); err != nil {
		log.Warn("loading device entries", "error", err)
	}

	if opts.Assets != nil {
		// Embedded files carry no date to revalidate against: without this a
		// browser may keep old pages and scripts after an update.
		files := http.FileServerFS(opts.Assets)
		s.mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r)
		}))
	}
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	s.mux.ServeHTTP(rec, r)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		s.log.Debug("request",
			"method", r.Method, "path", r.URL.Path,
			"status", rec.status, "took", time.Since(start).Round(time.Millisecond))
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	body := map[string]any{
		"status":  "ok",
		"mode":    s.mode,
		"version": s.version,
		"home":    s.home,
		"logout":  s.logout,
		"time":    time.Now().UTC(),
	}
	if err := s.store.Ping(ctx); err != nil {
		body["status"] = "degraded"
		body["error"] = err.Error()
		writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleServices(w http.ResponseWriter, _ *http.Request) {
	type svc struct {
		Port int    `json:"port"`
		Name string `json:"name"`
		Addr string `json:"addr,omitempty"` // only on this device
	}
	out := make([]svc, 0, len(s.cfg.Services))
	for port, name := range s.cfg.Services {
		out = append(out, svc{Port: port, Name: name})
	}
	for _, v := range s.dir.Services() {
		out = append(out, svc{Port: int(v.Port), Name: v.Name, Addr: v.Addr})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Port < out[j].Port
	})
	writeJSON(w, http.StatusOK, out)
}

// handleFilterFields lists the fields the advanced filter accepts, so the UI
// can show them without hardcoding a second copy of the list.
func (s *Server) handleFilterFields(w http.ResponseWriter, _ *http.Request) {
	type field struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	kinds := map[filter.Kind]string{
		filter.KindString: "string",
		filter.KindNumber: "number",
		filter.KindAddr:   "address",
	}
	out := []field{}
	// The either-end fields first: they are what people reach for.
	for _, name := range filter.PairFields() {
		out = append(out, field{Name: name, Kind: "either end"})
	}
	for _, f := range filter.Fields() {
		out = append(out, field{Name: f.Name, Kind: kinds[f.Kind]})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGraph(w http.ResponseWriter, r *http.Request) {
	q, err := s.parseQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rings, err := s.parseRings(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	cluster, err := s.parseClusters(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	g, err := s.builder.Build(r.Context(), s.store, q, rings, cluster)
	if err != nil {
		s.log.Error("building graph", "error", err)
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// handleGroup returns the subgraph of a single group: its devices and every
// edge attached to them.
func (s *Server) handleGroup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("group name missing"))
		return
	}
	q, err := s.parseQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	// The requested group is always expanded in this view.
	q.Expanded[name] = true

	g, err := s.builder.Build(r.Context(), s.store, q, flow.RingsOff, flow.ClusterNone)
	if err != nil {
		s.log.Error("building group", "group", name, "error", err)
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, subgraphOf(g, name))
}

// subgraphOf cuts the devices of one group and their edges out of the full
// graph.
func subgraphOf(g *flow.Graph, group string) *flow.Graph {
	keep := map[string]bool{}
	out := &flow.Graph{Meta: g.Meta}
	for _, n := range g.Nodes {
		if n.Kind == flow.KindDevice && n.Group == group {
			keep[n.ID] = true
			out.Nodes = append(out.Nodes, n)
		}
		if n.Kind == flow.KindGroup && n.Group == group {
			out.Nodes = append(out.Nodes, n)
		}
	}
	for _, e := range g.Edges {
		if keep[e.Source] || keep[e.Target] {
			out.Edges = append(out.Edges, e)
		}
	}
	out.Meta.Nodes = len(out.Nodes)
	out.Meta.Edges = len(out.Edges)
	return out
}

// flowTable builds the table from the query parameters.
func (s *Server) flowTable(r *http.Request) (*flow.FlowTable, error) {
	q, err := s.parseQuery(r)
	if err != nil {
		return nil, badRequest{err}
	}
	mode := r.URL.Query().Get("by")
	switch mode {
	case "", flow.ByDevice, flow.ByGroup, flow.ByView:
	default:
		return nil, badRequest{fmt.Errorf("by must be device, group or view, not %q", mode)}
	}

	limit := s.cfg.Graph.MaxRows
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return nil, badRequest{fmt.Errorf("limit %q is not a positive number", raw)}
		}
		if n < limit || limit == 0 {
			limit = n
		}
	}
	return s.builder.Table(r.Context(), s.store, q, mode, limit)
}

// badRequest marks errors the caller caused.
type badRequest struct{ error }

func (s *Server) handleFlows(w http.ResponseWriter, r *http.Request) {
	table, err := s.flowTable(r)
	if err != nil {
		s.writeTableError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, table)
}

// csvColumns is the column order of the export. cols= selects a subset in
// exactly that order.
var csvColumns = []string{
	"srcAddr", "srcName", "srcGroup", "srcSite", "srcRole",
	"dstAddr", "dstName", "dstGroup", "dstSite", "dstRole",
	"port", "service", "proto", "path", "bytes", "packets", "flows",
}

func csvValue(row flow.FlowRow, col string) string {
	switch col {
	case "srcAddr":
		return row.SrcAddr
	case "srcName":
		return row.SrcName
	case "srcGroup":
		return row.SrcGroup
	case "srcSite":
		return row.SrcSite
	case "srcRole":
		return row.SrcRole
	case "dstAddr":
		return row.DstAddr
	case "dstName":
		return row.DstName
	case "dstGroup":
		return row.DstGroup
	case "dstSite":
		return row.DstSite
	case "dstRole":
		return row.DstRole
	case "port":
		return strconv.Itoa(int(row.Port))
	case "service":
		return row.Service
	case "proto":
		return row.Proto
	case "path":
		return row.Path
	case "bytes":
		return strconv.FormatUint(row.Bytes, 10)
	case "packets":
		return strconv.FormatUint(row.Packets, 10)
	case "flows":
		return strconv.FormatUint(row.Flows, 10)
	}
	return ""
}

func (s *Server) handleFlowsCSV(w http.ResponseWriter, r *http.Request) {
	cols := csvColumns
	if raw := strings.TrimSpace(r.URL.Query().Get("cols")); raw != "" {
		known := map[string]bool{}
		for _, c := range csvColumns {
			known[c] = true
		}
		cols = nil
		for _, c := range strings.Split(raw, ",") {
			c = strings.TrimSpace(c)
			if !known[c] {
				writeError(w, http.StatusBadRequest, fmt.Errorf("unknown column %q", c))
				return
			}
			cols = append(cols, c)
		}
	}

	table, err := s.flowTable(r)
	if err != nil {
		s.writeTableError(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=\"akvarelo-%s.csv\"", time.Now().UTC().Format("2006-01-02-1504")))
	cw := csv.NewWriter(w)
	if err := cw.Write(cols); err != nil {
		s.log.Error("writing csv", "error", err)
		return
	}
	line := make([]string, len(cols))
	for _, row := range table.Rows {
		for i, c := range cols {
			line[i] = csvValue(row, c)
		}
		if err := cw.Write(line); err != nil {
			s.log.Error("writing csv", "error", err)
			return
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		s.log.Error("finishing csv", "error", err)
	}
}

func (s *Server) writeTableError(w http.ResponseWriter, err error) {
	var bad badRequest
	if errors.As(err, &bad) {
		writeError(w, http.StatusBadRequest, bad.error)
		return
	}
	s.log.Error("flow table", "error", err)
	writeError(w, http.StatusInternalServerError, err)
}

// parseRings reads the ring mode from the URL, falling back to the configured
// default.
func (s *Server) parseRings(r *http.Request) (string, error) {
	raw := r.URL.Query().Get("rings")
	switch raw {
	case "":
		return s.cfg.Graph.Rings, nil
	case flow.RingsScope, flow.RingsOff:
		return raw, nil
	}
	return "", fmt.Errorf("rings must be scope or off, not %q", raw)
}

// parseClusters reads the cluster mode from the URL, falling back to the
// configured default.
func (s *Server) parseClusters(r *http.Request) (string, error) {
	raw := r.URL.Query().Get("cluster")
	switch raw {
	case "":
		return s.cfg.Graph.Clusters, nil
	case flow.ClusterNone, flow.ClusterSite, flow.ClusterRole, flow.ClusterSiteRole:
		return raw, nil
	}
	return "", fmt.Errorf("cluster must be none, site, role or site-role, not %q", raw)
}

// parseQuery reads the time window, filters and expanded groups from the URL.
func (s *Server) parseQuery(r *http.Request) (flow.Query, error) {
	v := r.URL.Query()
	q := flow.Query{
		Expanded:  map[string]bool{},
		Search:    strings.TrimSpace(v.Get("q")),
		Direction: flow.ParseDirection(v.Get("dir")),
	}

	window := s.cfg.Graph.DefaultWindow
	if raw := v.Get("window"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return q, fmt.Errorf("window %q: %w", raw, err)
		}
		if d <= 0 {
			return q, fmt.Errorf("window must be positive")
		}
		window = d
	}
	if max := s.cfg.Graph.MaxWindow; max > 0 && window > max {
		window = max
	}

	// The window ends on a 30 s step, so the graph, the table and every
	// filter change within that time share one cached load of the window
	// instead of asking ClickHouse again for a window a few seconds later.
	now := time.Now().Truncate(windowStep)
	q.To = now
	if raw := v.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return q, fmt.Errorf("to %q: %w", raw, err)
		}
		q.To = t
	}
	q.From = q.To.Add(-window)
	if raw := v.Get("from"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return q, fmt.Errorf("from %q: %w", raw, err)
		}
		q.From = t
	}

	if raw := v.Get("filter"); strings.TrimSpace(raw) != "" {
		expr, err := filter.Parse(raw)
		if err != nil {
			return q, fmt.Errorf("filter: %w", err)
		}
		q.Filter = expr
	}

	if raw := strings.TrimSpace(v.Get("port")); raw != "" {
		if err := s.parsePort(raw, &q); err != nil {
			return q, err
		}
	}

	for _, raw := range v["expanded"] {
		for _, name := range strings.Split(raw, ",") {
			if name = strings.TrimSpace(name); name != "" {
				q.Expanded[name] = true
			}
		}
	}

	// Bubbles whose collapsed/open state the user flipped (cluster ids
	// contain commas only if a site does, so one per parameter).
	for _, id := range v["bubble"] {
		if id = strings.TrimSpace(id); id != "" {
			if q.Toggled == nil {
				q.Toggled = map[string]bool{}
			}
			q.Toggled[id] = true
		}
	}

	err := q.Validate()
	return q, err
}

// windowStep rounds the end of open windows; see parseQuery.
const windowStep = 30 * time.Second

// portName matches what flow.ServiceName calls a port without a name.
var portName = regexp.MustCompile(`^(icmp|icmpv6|gre|esp|sctp|\d+|(tcp|udp|sctp|\d+)/(high|\d+))$`)

// parsePort accepts a port number or a service by its name: from the service
// table, entered for a device, or as shown for a port without a name
// ("tcp/8123", "tcp/high").
func (s *Server) parsePort(raw string, q *flow.Query) error {
	if n, err := strconv.Atoi(raw); err == nil {
		if n < 0 || n > 65535 {
			return fmt.Errorf("port %d is outside 0-65535", n)
		}
		q.Port = uint16(n)
		return nil
	}
	known := portName.MatchString(strings.ToLower(raw))
	for _, name := range s.cfg.Services {
		known = known || strings.EqualFold(name, raw)
	}
	for _, v := range s.dir.Services() {
		known = known || strings.EqualFold(v.Name, raw)
	}
	if !known {
		return fmt.Errorf("unknown service %q", raw)
	}
	q.Service = raw
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("writing response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// readJSON decodes the request body into v. A failure is answered with 400
// (413 when the body is too large) and reported as false.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v)
	if err == nil {
		return true
	}
	status := http.StatusBadRequest
	var big *http.MaxBytesError
	if errors.As(err, &big) {
		status = http.StatusRequestEntityTooLarge
	}
	writeError(w, status, err)
	return false
}
