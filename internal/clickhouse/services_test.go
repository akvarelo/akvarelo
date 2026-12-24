package clickhouse

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/flow"
)

const sqlRow = `{"src":"::ffff:10.20.20.5","dst":"::ffff:10.20.10.25","src_net":"Clients","dst_net":"Server","proto":6,"port":50421,"bytes":9000,"packets":10,"flows":3,"first":1765280000,"last":1765280300}
{"src":"::ffff:10.20.20.5","dst":"::ffff:10.20.10.26","src_net":"Clients","dst_net":"Server","proto":6,"port":50421,"bytes":100,"packets":1,"flows":1,"first":1765280000,"last":1765280300}
`

func answer(t *testing.T, fn func(sql string) string) *Store {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, fn(string(b)))
	}))
	t.Cleanup(srv.Close)
	s, err := New(config.ClickHouseConfig{Addr: srv.URL, Database: "default", Table: "flows", Timeout: 5 * time.Second},
		map[int]string{1433: "MSSQL", 51820: "WireGuard"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = &flow.Directory{}
	return s
}

// A named port reaches the query (it decides who the server is) and the name
// is the device's only; the other device keeps the plain port.
func TestDeviceService(t *testing.T) {
	var sql string
	s := answer(t, func(q string) string { sql = q; return sqlRow })
	s.Dir.Set([]flow.DeviceEntry{{Addr: "10.20.10.25", Extra: []string{"10.20.11.25"}}},
		flow.DeviceService{Addr: "10.20.11.25", Proto: "tcp", Port: 50421, Name: "MSSQL"})
	q := query()
	q.Expanded = map[string]bool{"Server": true}
	aggs, err := s.Aggregate(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(aggs) != 2 || aggs[0].Service != "MSSQL" || !aggs[0].Named || aggs[1].Service != "tcp/50421" || aggs[1].Named {
		t.Errorf("services: %+v", aggs)
	}
	// both addresses of the device
	for _, want := range []string{"SrcPort IN (50421, 50421) AND (SrcAddr, Proto, SrcPort) IN (",
		"(toIPv6('10.20.10.25'), 6, 50421)", "(toIPv6('10.20.11.25'), 6, 50421)", "DstPort BETWEEN 1 AND 32767, 1, 0)"} {
		if !strings.Contains(sql, want) {
			t.Errorf("query lacks %q", want)
		}
	}

	// by name: the port from the table and the device's
	q.Service = "mssql"
	if aggs, err = s.Aggregate(context.Background(), q); err != nil || len(aggs) != 1 {
		t.Errorf("by name: %+v, %v", aggs, err)
	}
	if want := "(SrcPort IN (1433, 50421) OR DstPort IN (1433, 50421))"; !strings.Contains(sql, want) {
		t.Errorf("query lacks %q", want)
	}
	q.Service = "tcp/high"
	s.Forget()
	if _, err = s.Aggregate(context.Background(), q); err != nil || strings.Contains(sql, "OR DstPort IN") {
		t.Error("tcp/high can be on any port, but the query is narrowed")
	}
}

func TestServiceCandidates(t *testing.T) {
	s := answer(t, func(q string) string {
		if strings.Contains(q, "1434") {
			return `{"addr":"::ffff:10.20.10.25","port":1434}` + "\n" + `{"addr":"::ffff:10.20.10.10","port":135}` + "\n"
		}
		row := func(addr, port string) string {
			return `{"addr":"` + addr + `","proto":6,"port":` + port + `,"clients":5,"flows":90,"bytes":10}` + "\n"
		}
		return row("::ffff:10.20.10.25", "50421") + row("::ffff:10.20.10.10", "49671") + row("::ffff:10.20.10.30", "40000") +
			row("::ffff:10.20.10.31", "51820") + row("::ffff:203.0.113.9", "50000") + row("::ffff:10.20.10.32", "50001")
	})
	s.Dir.Set(nil, flow.DeviceService{Addr: "10.20.10.32", Proto: "tcp", Port: 50001, Name: "Backup"})
	got, err := s.ServiceCandidates(context.Background(), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// left out: in the port table, on the internet, already named
	if len(got) != 3 || got[0].Guess != "MSSQL" || got[1].Guess != "RPC" || got[2].Guess != "" {
		t.Errorf("candidates: %+v", got)
	}
}
