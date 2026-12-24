package clickhouse

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/akvarelo/akvarelo/internal/asn"
	"github.com/akvarelo/akvarelo/internal/exporters"
)

// This file is the writing side: the tables a goflow2 collector fills, and
// the lists Akvarelo keeps in them (exporter names, AS). A database that
// another collector (Akvorado) looks after is only read.

//go:embed schema.sql
var schema string

var sourceRE = regexp.MustCompile(`\{\{source (\w+)\}\}`)

const keptView = "CREATE MATERIALIZED VIEW IF NOT EXISTS "

func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// statements fills in schema.sql and splits it: the HTTP interface takes
// one statement at a time.
func (s *Store) statements(kafka string) []string {
	sql := strings.ReplaceAll(schema, "{{kafka}}", quote(kafka))
	sql = sourceRE.ReplaceAllStringFunc(sql, func(m string) string {
		src := "CLICKHOUSE(DB " + quote(s.cfg.Database) + " TABLE " + quote(sourceRE.FindStringSubmatch(m)[1])
		if s.cfg.Username != "" {
			src += " USER " + quote(s.cfg.Username) + " PASSWORD " + quote(s.cfg.Password)
		}
		return src + ")"
	})
	var lines []string
	for _, l := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "--") {
			lines = append(lines, l)
		}
	}
	var out []string
	for _, st := range strings.Split(strings.Join(lines, "\n"), ";\n") {
		if st = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(st), ";")); st != "" {
			out = append(out, st)
			// A view that is kept takes over a changed query.
			if head, query, ok := strings.Cut(st, " AS\n"); ok && strings.HasPrefix(head, keptView) {
				name := strings.Fields(strings.TrimPrefix(head, keptView))[0]
				out = append(out, "ALTER TABLE "+name+" MODIFY QUERY\n"+query)
			}
		}
	}
	return out
}

// exec runs one statement that changes something; data is what an INSERT
// reads, or nil.
func (s *Store) exec(ctx context.Context, sql string, data io.Reader) error {
	v := url.Values{}
	body := io.Reader(strings.NewReader(sql))
	if data != nil {
		v.Set("query", sql)
		body = data
	}
	return s.send(ctx, &http.Client{Transport: s.client.Transport}, v, body, nil)
}

func (s *Store) hasTable(ctx context.Context, name string) (bool, error) {
	found := false
	err := s.query(ctx, "SELECT name FROM system.tables WHERE database = {db:String} AND name = {name:String} FORMAT JSONEachRow",
		map[string]string{"db": s.cfg.Database, "name": name}, func([]byte) error { found = true; return nil })
	return found, err
}

// Up reports whether ClickHouse answers.
func (s *Store) Up(ctx context.Context) bool {
	return s.query(ctx, "SELECT 1 FORMAT JSONEachRow", nil, nil) == nil
}

// CreateTables creates the tables, dictionaries and views for flows that
// goflow2 writes to the Kafka topic "flows", or updates them. It leaves a
// flows table alone that someone else created.
func (s *Store) CreateTables(ctx context.Context, kafka string) error {
	flows, err := s.hasTable(ctx, "flows")
	if err != nil {
		return err
	}
	ours, err := s.hasTable(ctx, "asn_prefixes")
	if err != nil {
		return err
	}
	if flows && !ours {
		return errors.New("database " + s.cfg.Database + " has a flows table of another collector; nothing changed")
	}
	// A new flows_queue makes Kafka wait up to a minute before it hands out
	// flows again. The comment on flows_mv, which is created after it, tells
	// what the tables were made from; nothing new, nothing to do.
	sts := s.statements(kafka)
	mark := fmt.Sprintf("schema %x", sha256.Sum256([]byte(strings.Join(sts, ";"))))
	done := false
	if err := s.query(ctx, "SELECT comment FROM system.tables WHERE database = {db:String} AND name = 'flows_mv' AND comment = {mark:String} FORMAT JSONEachRow",
		map[string]string{"db": s.cfg.Database, "mark": mark}, func([]byte) error { done = true; return nil }); err != nil {
		return err
	}
	if done {
		return nil
	}
	for _, st := range append(sts, "ALTER TABLE flows_mv MODIFY COMMENT "+quote(mark)) {
		if err := s.exec(ctx, st, nil); err != nil {
			first, _, _ := strings.Cut(st, "\n")
			return fmt.Errorf("%s: %w", first, err)
		}
	}
	return nil
}

// replace swaps the whole content of a list table at once and reloads the
// dictionary that reads it.
func (s *Store) replace(ctx context.Context, table, dictionary string, csv []byte) error {
	next := table + "_new"
	steps := []struct {
		sql  string
		data io.Reader
	}{
		{"DROP TABLE IF EXISTS " + next, nil},
		{"CREATE TABLE " + next + " AS " + table, nil},
		{"INSERT INTO " + next + " FORMAT CSVWithNames", bytes.NewReader(csv)},
		{"ALTER TABLE " + table + " REPLACE PARTITION tuple() FROM " + next, nil},
		{"DROP TABLE " + next, nil},
		{"SYSTEM RELOAD DICTIONARY " + dictionary, nil},
	}
	if bytes.Count(csv, []byte("\n")) <= 1 { // only the header
		steps = steps[4:]
		steps[0].sql = "TRUNCATE TABLE " + table
	}
	for _, st := range steps {
		if err := s.exec(ctx, st.sql, st.data); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

// SetExporters stores the exporter list; new flows carry its names.
func (s *Store) SetExporters(ctx context.Context, list []exporters.Exporter) error {
	return s.replace(ctx, "exporter_list", "exporters", exportersCSV(list))
}

func exportersCSV(list []exporters.Exporter) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.Write([]string{"addr", "name", "sampling"}) // a Buffer takes everything
	for _, e := range list {
		_ = w.Write([]string{e.Addr.String(), e.Name, strconv.FormatUint(uint64(max(e.Sampling, 1)), 10)})
	}
	w.Flush()
	return b.Bytes()
}

const (
	asnRefresh = 7 * 24 * time.Hour
	asnRetry   = 6 * time.Hour
	tablesWait = 15 * time.Second // until -create-tables has run
)

// KeepExporters stores the list whenever it changed, until ctx ends.
func (s *Store) KeepExporters(ctx context.Context, list func() ([]exporters.Exporter, error)) {
	var last []byte
	for {
		wait := 15 * time.Second
		if ok, err := s.hasTable(ctx, "exporter_list"); err != nil || !ok {
			wait = tablesWait
		} else if l, err := list(); err != nil {
			s.log.Warn("exporters", "error", err)
		} else if next := exportersCSV(l); last == nil || !bytes.Equal(next, last) {
			if err := s.SetExporters(ctx, l); err != nil {
				s.log.Warn("exporters", "error", err)
			} else {
				last = next
			}
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// KeepASN loads the AS table from url once a week, until ctx ends. Without
// internet access the table stays as it is and is tried again later.
func (s *Store) KeepASN(ctx context.Context, url string) {
	for {
		wait := asnRetry
		if ok, err := s.hasTable(ctx, "asn_prefix_list"); err != nil || !ok {
			wait = tablesWait
		} else if age, err := s.asnAge(ctx); err != nil {
			s.log.Warn("AS table", "error", err)
		} else if age > asnRefresh {
			if err := s.updateASN(ctx, url); err != nil {
				s.log.Warn("AS table", "url", url, "error", err)
			}
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// asnAge is the age of the stored AS table; empty counts as very old.
func (s *Store) asnAge(ctx context.Context) (time.Duration, error) {
	var last int64
	err := s.query(ctx, `SELECT toUnixTimestamp(max(modification_time)) AS last FROM system.parts
WHERE active AND rows > 0 AND database = {db:String} AND table = 'asn_prefix_list' FORMAT JSONEachRow`,
		map[string]string{"db": s.cfg.Database}, func(b []byte) error {
			var r struct{ Last int64 }
			err := json.Unmarshal(b, &r)
			last = r.Last
			return err
		})
	return time.Since(time.Unix(last, 0)), err
}

func (s *Store) updateASN(ctx context.Context, url string) error {
	prefixes, names, ranges, err := asn.Download(ctx, url)
	if err != nil {
		return err
	}
	if err := s.replace(ctx, "asn_list", "asns", names); err != nil {
		return err
	}
	if err := s.replace(ctx, "asn_prefix_list", "asn_prefixes", prefixes); err != nil {
		return err
	}
	s.noASNames.Store(false)
	s.noASPrefixes.Store(false)
	s.Forget()
	s.log.Info("AS table updated", "ranges", ranges)
	return nil
}
