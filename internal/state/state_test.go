package state

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/akvarelo/akvarelo/internal/filter"
	"github.com/akvarelo/akvarelo/internal/flow"
)

func open(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestDiagrams(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if err := db.PutDiagram(ctx, Diagram{ID: "t1", Name: "AD", Data: json.RawMessage(`{"members":["dev:10.0.0.1"]}`)}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutDiagram(ctx, Diagram{ID: "t1", Name: "AD core", Data: json.RawMessage(`{"members":[]}`)}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutDiagram(ctx, Diagram{ID: "../x", Data: json.RawMessage(`{}`)}); err == nil {
		t.Error("bad id accepted")
	}
	if err := db.PutDiagram(ctx, Diagram{ID: "t2", Data: json.RawMessage(`{`)}); err == nil {
		t.Error("bad JSON accepted")
	}
	list, err := db.Diagrams(ctx, false)
	if err != nil || len(list) != 1 || list[0].Name != "AD core" || list[0].Data != nil {
		t.Fatalf("list = %+v, %v", list, err)
	}
	d, err := db.Diagram(ctx, "t1")
	if err != nil || string(d.Data) != `{"members":[]}` {
		t.Fatalf("get = %+v, %v", d, err)
	}
	if err := db.DeleteDiagram(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Diagram(ctx, "t1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

func TestDocuments(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if d, err := db.Document(ctx, "objects"); err != nil || string(d) != "null" {
		t.Fatalf("empty = %s, %v", d, err)
	}
	if err := db.PutDocument(ctx, "objects", json.RawMessage(`[{"id":"o1"}]`)); err != nil {
		t.Fatal(err)
	}
	if d, _ := db.Document(ctx, "objects"); string(d) != `[{"id":"o1"}]` {
		t.Errorf("got %s", d)
	}
}

func TestFilterTemplates(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	for _, f := range BuiltInFilters {
		if _, err := filter.Parse(f.Expr); err != nil {
			t.Errorf("built-in %s: %v", f.ID, err)
		}
	}
	if err := db.PutFilterTemplate(ctx, FilterTemplate{ID: "no-multicast", Name: "x", Expr: "Port = 1"}); err == nil {
		t.Error("built-in overwritten")
	}
	if err := db.PutFilterTemplate(ctx, FilterTemplate{ID: "teams", Name: "Hide Teams media", Expr: "Port < 50000 OR Port > 59999"}); err != nil {
		t.Fatal(err)
	}
	list, err := db.FilterTemplates(ctx)
	if err != nil || len(list) != len(BuiltInFilters)+1 || list[len(list)-1].ID != "teams" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := db.DeleteFilterTemplate(ctx, "no-ephemeral"); err == nil {
		t.Error("built-in deleted")
	}
}

func TestDevices(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if err := db.PutDevice(ctx, flow.DeviceEntry{Addr: "10.0.0.10", Name: "dc01", Extra: []string{"::ffff:10.0.1.10", "10.0.0.10"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutDevice(ctx, flow.DeviceEntry{Addr: "10.0.0.2", Name: "fw", Extra: []string{"10.0.1.10"}}); err == nil {
		t.Error("address taken twice")
	}
	if err := db.PutDevice(ctx, flow.DeviceEntry{Addr: "10.0.0.3"}); err == nil {
		t.Error("empty entry accepted")
	}
	if err := db.PutDevice(ctx, flow.DeviceEntry{Addr: "10.0.0.2", Name: "fw"}); err != nil {
		t.Fatal(err)
	}
	list, err := db.Devices(ctx)
	if err != nil || len(list) != 2 || list[0].Addr != "10.0.0.2" || len(list[1].Extra) != 1 || list[1].Extra[0] != "10.0.1.10" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	var d flow.Directory
	d.Set(list)
	if n, ok := d.Name("10.0.1.10"); !ok || n != "dc01" || d.Main("10.0.1.10") != "10.0.0.10" {
		t.Errorf("directory: %q %v %s", n, ok, d.Main("10.0.1.10"))
	}
}

func TestExportImport(t *testing.T) {
	ctx := context.Background()
	a, b := open(t), open(t)
	a.PutDiagram(ctx, Diagram{ID: "t1", Name: "AD", Data: json.RawMessage(`{"id":"t1"}`)})
	a.PutDocument(ctx, "objects", json.RawMessage(`[{"id":"o1"}]`))
	a.PutFilterTemplate(ctx, FilterTemplate{ID: "own", Name: "Own", Expr: "Port = 1"})
	a.PutDevice(ctx, flow.DeviceEntry{Addr: "10.0.0.1", Name: "x", Extra: []string{"10.0.0.2"}})
	b.PutDiagram(ctx, Diagram{ID: "old", Name: "gone", Data: json.RawMessage(`{}`)})

	d, err := a.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(d)
	var back Dump
	json.Unmarshal(raw, &back)
	if err := b.Import(ctx, back); err != nil {
		t.Fatal(err)
	}
	got, _ := b.Export(ctx)
	if len(got.Diagrams) != 1 || got.Diagrams[0].ID != "t1" || string(got.Objects) != `[{"id":"o1"}]` ||
		len(got.FilterTemplates) != 1 || len(got.Devices) != 1 || got.Devices[0].Extra[0] != "10.0.0.2" {
		t.Errorf("after import: %+v", got)
	}
}

func TestDeviceServices(t *testing.T) {
	ctx := context.Background()
	open := func() *DB {
		db, err := Open(filepath.Join(t.TempDir(), "s.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open()
	if l, err := db.DeviceServices(ctx); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("empty: %v, %v", l, err)
	}
	ok := flow.DeviceService{Addr: "::ffff:192.0.2.25", Proto: "TCP", Port: 50421, Name: " MSSQL "}
	for _, bad := range [][]flow.DeviceService{
		{{Addr: "x", Proto: "tcp", Port: 1, Name: "A"}},
		{{Addr: "192.0.2.1", Proto: "icmp", Port: 1, Name: "A"}},
		{{Addr: "192.0.2.1", Proto: "tcp", Name: "A"}},
		{{Addr: "192.0.2.1", Proto: "tcp", Port: 1, Name: "443"}},
		{{Addr: "192.0.2.1", Proto: "tcp", Port: 1, Name: "tcp/high"}},
		{ok, ok},
	} {
		if err := db.PutDeviceServices(ctx, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := db.PutDeviceServices(ctx, []flow.DeviceService{ok}); err != nil {
		t.Fatal(err)
	}
	d, err := db.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other := open()
	if err := other.Import(ctx, d); err != nil {
		t.Fatal(err)
	}
	l, err := other.DeviceServices(ctx)
	if err != nil || len(l) != 1 || l[0] != (flow.DeviceService{Addr: "192.0.2.25", Proto: "tcp", Port: 50421, Name: "MSSQL"}) {
		t.Errorf("after export and import: %+v, %v", l, err)
	}
}
