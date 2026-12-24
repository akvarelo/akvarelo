// Package state keeps what users edit - diagrams, custom objects and filter
// templates - in one SQLite file. Diagrams and objects are stored as the JSON
// documents the web UI works with; the server does not interpret them.
package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/akvarelo/akvarelo/internal/flow"
)

// ErrNotFound is returned for unknown ids.
var ErrNotFound = errors.New("not found")

// validID keeps ids short and safe for URLs and file names.
var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidID reports whether s can be used as an id.
func ValidID(s string) bool { return validID.MatchString(s) }

const schema = `
CREATE TABLE IF NOT EXISTS diagrams (
  id      TEXT PRIMARY KEY,
  name    TEXT NOT NULL,
  data    TEXT NOT NULL,
  updated TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS documents (
  key     TEXT PRIMARY KEY,
  data    TEXT NOT NULL,
  updated TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS filter_templates (
  id   TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  expr TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS devices (
  addr    TEXT PRIMARY KEY,
  name    TEXT NOT NULL,
  extra   TEXT NOT NULL, -- JSON list of further addresses
  note    TEXT NOT NULL,
  updated TEXT NOT NULL
);`

// DB is the state database.
type DB struct {
	db *sql.DB
}

// Open opens or creates the database file.
func Open(path string) (*DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; SQLite serialises anyway
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("state %s: %w", path, err)
	}
	return &DB{db: db}, nil
}

// Close closes the database.
func (s *DB) Close() error { return s.db.Close() }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// Diagram is one diagram as the UI stores it.
type Diagram struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Updated string          `json:"updated"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Diagrams lists all diagrams; with full the documents are included.
func (s *DB) Diagrams(ctx context.Context, full bool) ([]Diagram, error) {
	q := `SELECT id, name, updated, '' FROM diagrams ORDER BY name`
	if full {
		q = `SELECT id, name, updated, data FROM diagrams ORDER BY name`
	}
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Diagram{}
	for rows.Next() {
		var d Diagram
		var data string
		if err := rows.Scan(&d.ID, &d.Name, &d.Updated, &data); err != nil {
			return nil, err
		}
		if data != "" {
			d.Data = json.RawMessage(data)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Diagram returns one diagram with its document.
func (s *DB) Diagram(ctx context.Context, id string) (Diagram, error) {
	d := Diagram{ID: id}
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT name, updated, data FROM diagrams WHERE id = ?`, id).
		Scan(&d.Name, &d.Updated, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	d.Data = json.RawMessage(data)
	return d, err
}

// PutDiagram creates or replaces a diagram.
func (s *DB) PutDiagram(ctx context.Context, d Diagram) error {
	if !ValidID(d.ID) {
		return fmt.Errorf("invalid id %q", d.ID)
	}
	if !json.Valid(d.Data) {
		return errors.New("diagram data is not valid JSON")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO diagrams (id, name, data, updated) VALUES (?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, data = excluded.data, updated = excluded.updated`,
		d.ID, d.Name, string(d.Data), now())
	return err
}

// DeleteDiagram removes a diagram; unknown ids are not an error.
func (s *DB) DeleteDiagram(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM diagrams WHERE id = ?`, id)
	return err
}

// Document returns a named JSON document (e.g. "objects"), or null.
func (s *DB) Document(ctx context.Context, key string) (json.RawMessage, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM documents WHERE key = ?`, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return json.RawMessage("null"), nil
	}
	return json.RawMessage(data), err
}

// PutDocument stores a named JSON document.
func (s *DB) PutDocument(ctx context.Context, key string, data json.RawMessage) error {
	if !json.Valid(data) {
		return errors.New("document is not valid JSON")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO documents (key, data, updated) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET data = excluded.data, updated = excluded.updated`,
		key, string(data), now())
	return err
}

// FilterTemplate is a named filter expression. Built-in templates cannot be
// changed or deleted.
type FilterTemplate struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Expr    string `json:"expr"`
	BuiltIn bool   `json:"builtin,omitempty"`
}

// BuiltInFilters are always there.
var BuiltInFilters = []FilterTemplate{
	{ID: "no-multicast", Name: "Hide multicast and broadcast", Expr: `DstGroup NOT IN ("Multicast", "Broadcast")`, BuiltIn: true},
	{ID: "no-ephemeral", Name: "Hide ephemeral ports (49152+)", Expr: `Port < 49152`, BuiltIn: true},
	{ID: "well-known", Name: "Only well-known ports (< 1024)", Expr: `Port < 1024`, BuiltIn: true},
	{ID: "internal-only", Name: "Internal traffic only", Expr: `SrcScope = "internal" AND DstScope = "internal"`, BuiltIn: true},
}

func builtIn(id string) bool {
	for _, f := range BuiltInFilters {
		if f.ID == id {
			return true
		}
	}
	return false
}

// FilterTemplates returns the built-in templates followed by the own ones.
func (s *DB) FilterTemplates(ctx context.Context) ([]FilterTemplate, error) {
	out := append([]FilterTemplate{}, BuiltInFilters...)
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, expr FROM filter_templates ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f FilterTemplate
		if err := rows.Scan(&f.ID, &f.Name, &f.Expr); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// PutFilterTemplate creates or replaces an own template.
func (s *DB) PutFilterTemplate(ctx context.Context, f FilterTemplate) error {
	if !ValidID(f.ID) || builtIn(f.ID) {
		return fmt.Errorf("invalid id %q", f.ID)
	}
	if f.Name == "" || f.Expr == "" {
		return errors.New("name and expression are needed")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO filter_templates (id, name, expr) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, expr = excluded.expr`, f.ID, f.Name, f.Expr)
	return err
}

// DeleteFilterTemplate removes an own template.
func (s *DB) DeleteFilterTemplate(ctx context.Context, id string) error {
	if builtIn(id) {
		return errors.New("built-in templates cannot be deleted")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM filter_templates WHERE id = ?`, id)
	return err
}

// Devices returns all device entries, ordered by address.
func (s *DB) Devices(ctx context.Context) ([]flow.DeviceEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT addr, name, extra, note FROM devices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []flow.DeviceEntry{}
	for rows.Next() {
		var e flow.DeviceEntry
		var extra string
		if err := rows.Scan(&e.Addr, &e.Name, &extra, &e.Note); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(extra), &e.Extra)
		out = append(out, e)
	}
	sortEntries(out)
	return out, rows.Err()
}

func sortEntries(list []flow.DeviceEntry) {
	key := func(s string) netip.Addr { a, _ := netip.ParseAddr(s); return a }
	sort.Slice(list, func(i, j int) bool { return key(list[i].Addr).Less(key(list[j].Addr)) })
}

// canonAddr parses and normalises an address.
func canonAddr(s string) (string, error) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return "", fmt.Errorf("%q is not an IP address", s)
	}
	return a.Unmap().String(), nil
}

// PutDevice creates or replaces the entry of one device. An address can
// belong to one device only.
func (s *DB) PutDevice(ctx context.Context, e flow.DeviceEntry) error {
	var err error
	if e.Addr, err = canonAddr(e.Addr); err != nil {
		return err
	}
	extra := []string{}
	seen := map[string]bool{e.Addr: true}
	for _, x := range e.Extra {
		c, err := canonAddr(x)
		if err != nil {
			return err
		}
		if !seen[c] {
			seen[c] = true
			extra = append(extra, c)
		}
	}
	all, err := s.Devices(ctx)
	if err != nil {
		return err
	}
	for _, o := range all {
		if o.Addr == e.Addr {
			continue
		}
		for _, a := range append([]string{o.Addr}, o.Extra...) {
			if seen[a] {
				return fmt.Errorf("%s already belongs to device %s", a, o.Addr)
			}
		}
	}
	if e.Name == "" && len(extra) == 0 && e.Note == "" {
		return errors.New("name, extra address or note needed")
	}
	raw, _ := json.Marshal(extra)
	_, err = s.db.ExecContext(ctx, `INSERT INTO devices (addr, name, extra, note, updated) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(addr) DO UPDATE SET name = excluded.name, extra = excluded.extra, note = excluded.note, updated = excluded.updated`,
		e.Addr, e.Name, string(raw), e.Note, now())
	return err
}

const keyServices = "device_services"

// a name that a filter or a port field cannot mistake for something else
var serviceNameRE = regexp.MustCompile(`^\p{L}[\p{L}\p{N} ._()+-]{0,39}$`)

// cleanServices checks and normalises a list of device services.
func cleanServices(list []flow.DeviceService) ([]flow.DeviceService, error) {
	out := make([]flow.DeviceService, 0, len(list))
	seen := map[string]bool{}
	for _, v := range list {
		var err error
		if v.Addr, err = canonAddr(strings.TrimSpace(v.Addr)); err != nil {
			return nil, err
		}
		v.Proto, v.Name = strings.ToLower(v.Proto), strings.TrimSpace(v.Name)
		id := fmt.Sprintf("%s %s/%d", v.Addr, v.Proto, v.Port)
		switch {
		case v.Proto != "tcp" && v.Proto != "udp":
			return nil, fmt.Errorf("%s: the protocol must be tcp or udp", id)
		case v.Port == 0:
			return nil, fmt.Errorf("%s: a port from 1 to 65535 is needed", v.Addr)
		case !serviceNameRE.MatchString(v.Name):
			return nil, fmt.Errorf("%s: the name must start with a letter and may hold letters, digits, spaces and . _ ( ) + - (at most 40)", id)
		case seen[id]:
			return nil, fmt.Errorf("%s is listed twice", id)
		}
		seen[id] = true
		out = append(out, v)
	}
	key := func(s string) netip.Addr { a, _ := netip.ParseAddr(s); return a }
	sort.SliceStable(out, func(i, j int) bool {
		if c := key(out[i].Addr).Compare(key(out[j].Addr)); c != 0 {
			return c < 0
		}
		return out[i].Port < out[j].Port
	})
	return out, nil
}

// DeviceServices returns the services users named on single devices.
func (s *DB) DeviceServices(ctx context.Context) ([]flow.DeviceService, error) {
	raw, err := s.Document(ctx, keyServices)
	if err != nil {
		return nil, err
	}
	out := []flow.DeviceService{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", keyServices, err)
	}
	if out == nil {
		out = []flow.DeviceService{}
	}
	return out, nil
}

// PutDeviceServices replaces that list.
func (s *DB) PutDeviceServices(ctx context.Context, list []flow.DeviceService) error {
	list, err := cleanServices(list)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.PutDocument(ctx, keyServices, raw)
}

// DeleteDevice removes the entry of one device.
func (s *DB) DeleteDevice(ctx context.Context, addr string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE addr = ?`, addr)
	return err
}

// Dump is the whole state as one document, for the appliance export.
type Dump struct {
	Diagrams        []Diagram            `json:"diagrams"`
	Objects         json.RawMessage      `json:"objects"`
	FilterTemplates []FilterTemplate     `json:"filter_templates"`
	Devices         []flow.DeviceEntry   `json:"devices"`
	DeviceServices  []flow.DeviceService `json:"device_services"`
}

// Export returns the whole state.
func (s *DB) Export(ctx context.Context) (Dump, error) {
	var d Dump
	var err error
	if d.Diagrams, err = s.Diagrams(ctx, true); err != nil {
		return d, err
	}
	if d.Objects, err = s.Document(ctx, "objects"); err != nil {
		return d, err
	}
	all, err := s.FilterTemplates(ctx)
	if err != nil {
		return d, err
	}
	d.FilterTemplates = []FilterTemplate{}
	for _, f := range all {
		if !f.BuiltIn {
			d.FilterTemplates = append(d.FilterTemplates, f)
		}
	}
	if d.Devices, err = s.Devices(ctx); err != nil {
		return d, err
	}
	d.DeviceServices, err = s.DeviceServices(ctx)
	return d, err
}

// Import replaces the whole state with d in one transaction.
func (s *DB) Import(ctx context.Context, d Dump) error {
	services, err := cleanServices(d.DeviceServices)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"diagrams", "documents", "filter_templates", "devices"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+t); err != nil {
			return err
		}
	}
	ts := now()
	for _, x := range d.Diagrams {
		if !ValidID(x.ID) || !json.Valid(x.Data) {
			return fmt.Errorf("diagram %q is invalid", x.ID)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO diagrams (id, name, data, updated) VALUES (?, ?, ?, ?)`,
			x.ID, x.Name, string(x.Data), ts); err != nil {
			return err
		}
	}
	if len(d.Objects) > 0 && string(d.Objects) != "null" {
		if !json.Valid(d.Objects) {
			return errors.New("objects are invalid")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO documents (key, data, updated) VALUES ('objects', ?, ?)`,
			string(d.Objects), ts); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(services)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO documents (key, data, updated) VALUES (?, ?, ?)`,
		keyServices, string(raw), ts); err != nil {
		return err
	}
	for _, f := range d.FilterTemplates {
		if !ValidID(f.ID) || builtIn(f.ID) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO filter_templates (id, name, expr) VALUES (?, ?, ?)`,
			f.ID, f.Name, f.Expr); err != nil {
			return err
		}
	}
	for _, e := range d.Devices {
		raw, _ := json.Marshal(e.Extra)
		if _, err := tx.ExecContext(ctx, `INSERT INTO devices (addr, name, extra, note, updated) VALUES (?, ?, ?, ?, ?)`,
			e.Addr, e.Name, string(raw), e.Note, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}
