package clickhouse

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/exporters"
)

// fakeServer records statements; tables are the names that exist.
func fakeServer(t *testing.T, tables ...string) (*Store, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(b), "FROM system.tables") {
			for _, n := range tables {
				if n == r.URL.Query().Get("param_name") || n == r.URL.Query().Get("param_mark") {
					io.WriteString(w, `{"name":"`+n+`"}`+"\n")
				}
			}
			return
		}
		if r.URL.Query().Get("readonly") != "" {
			t.Errorf("read-only: %s", b)
		}
		got = append(got, strings.TrimSpace(r.URL.Query().Get("query")+"\n"+string(b)))
	}))
	t.Cleanup(srv.Close)
	cfg := config.Default().ClickHouse
	cfg.Addr, cfg.Password = srv.URL, `it's`
	s, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, func() []string { mu.Lock(); defer mu.Unlock(); return got }
}

func TestCreateTables(t *testing.T) {
	s, got := fakeServer(t)
	if err := s.CreateTables(context.Background(), "kafka:9092"); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(got(), "\n;;\n")
	if n := len(got()); n != 15 {
		t.Errorf("%d statements, want 15", n)
	}
	for _, want := range []string{"kafka_broker_list = 'kafka:9092'", "CREATE TABLE IF NOT EXISTS flows (",
		`SOURCE(CLICKHOUSE(DB 'default' TABLE 'asn_list' USER 'default' PASSWORD 'it\'s'))`, "CREATE MATERIALIZED VIEW IF NOT EXISTS flows_1h_mv", "ALTER TABLE flows_1h_mv MODIFY QUERY\nSELECT"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing: %s", want)
		}
	}
	if strings.Contains(all, "{{") || strings.Contains(all, "-- ") {
		t.Error("placeholder or comment left")
	}
}

// The same schema again leaves the queue alone.
func TestCreateTablesAgain(t *testing.T) {
	s, got := fakeServer(t)
	if err := s.CreateTables(context.Background(), "kafka:9092"); err != nil {
		t.Fatal(err)
	}
	all := got()
	mark := strings.Trim(strings.TrimPrefix(all[len(all)-1], "ALTER TABLE flows_mv MODIFY COMMENT "), "'")
	s, got = fakeServer(t, "flows", "asn_prefixes", mark)
	if err := s.CreateTables(context.Background(), "kafka:9092"); err != nil || len(got()) != 0 {
		t.Errorf("error %v, statements %q", err, got())
	}
	if err := s.CreateTables(context.Background(), "other:9092"); err != nil || len(got()) == 0 {
		t.Errorf("another Kafka: error %v, %d statements", err, len(got()))
	}
}

// Akvorado's database has a flows table too: hands off.
func TestCreateTablesForeign(t *testing.T) {
	s, got := fakeServer(t, "flows", "asns")
	if err := s.CreateTables(context.Background(), "kafka:9092"); err == nil || len(got()) != 0 {
		t.Errorf("error %v, statements %q", err, got())
	}
}

func TestSetExporters(t *testing.T) {
	s, got := fakeServer(t)
	list := []exporters.Exporter{{Addr: netip.MustParseAddr("192.0.2.30"), Name: "vswitch01"}}
	if err := s.SetExporters(context.Background(), list); err != nil {
		t.Fatal(err)
	}
	if want := "INSERT INTO exporter_list_new FORMAT CSVWithNames\naddr,name,sampling\n192.0.2.30,vswitch01,1"; got()[2] != want {
		t.Errorf("insert:\n%s", got()[2])
	}
	n := len(got())
	if err := s.SetExporters(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if rest := got()[n:]; len(rest) != 2 || rest[0] != "TRUNCATE TABLE exporter_list" {
		t.Errorf("empty list: %q", rest)
	}
}
