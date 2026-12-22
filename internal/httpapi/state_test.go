package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/demo"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/state"
)

func stateServer(t *testing.T) *Server {
	t.Helper()
	db, err := state.Open(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir := &flow.Directory{}
	store := demo.New(nil)
	store.Dir = dir
	return New(Options{Config: config.Default(), Store: store, State: db, Dir: dir})
}

func call(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestDiagramExportImport(t *testing.T) {
	s := stateServer(t)
	if rec := call(t, s, "PUT", "/api/objects", `[{"id":"o1","name":"DCs"},{"id":"o2","name":"Other"}]`); rec.Code != http.StatusNoContent {
		t.Fatalf("put objects: %d %s", rec.Code, rec.Body)
	}
	tab := `{"name":"AD","data":{"id":"t1","name":"AD","members":["obj:o1","dev:10.0.0.1"]}}`
	if rec := call(t, s, "PUT", "/api/diagrams/t1", tab); rec.Code != http.StatusNoContent {
		t.Fatalf("put diagram: %d %s", rec.Code, rec.Body)
	}

	rec := call(t, s, "GET", "/api/diagrams/t1/export", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	var exp diagramExport
	if err := json.Unmarshal(rec.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	if exp.Format != exportFormat || len(exp.Objects) != 1 || objectID(exp.Objects[0]) != "o1" {
		t.Fatalf("export = %+v", exp)
	}

	// Import on an empty appliance: diagram and object arrive.
	s2 := stateServer(t)
	rec = call(t, s2, "POST", "/api/diagrams/import", rec.Body.String())
	if rec.Code != http.StatusOK {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	var res struct {
		IDs          []string `json:"ids"`
		ObjectsAdded int      `json:"objects_added"`
	}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.ObjectsAdded != 1 || len(res.IDs) != 1 || !state.ValidID(res.IDs[0]) {
		t.Fatalf("import result = %+v", res)
	}
	rec = call(t, s2, "GET", "/api/diagrams?full=1", "")
	var list []state.Diagram
	json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || !strings.Contains(string(list[0].Data), `"id":"`+res.IDs[0]+`"`) {
		t.Fatalf("diagrams after import = %s", rec.Body)
	}

	if rec := call(t, s2, "POST", "/api/diagrams/import", `{"format":"other"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("foreign file accepted: %d", rec.Code)
	}
}

func TestExportAllDiagrams(t *testing.T) {
	s := stateServer(t)
	call(t, s, "PUT", "/api/objects", `[{"id":"o1","name":"DCs"},{"id":"o2","name":"Other"}]`)
	for _, id := range []string{"t1", "t2"} {
		if rec := call(t, s, "PUT", "/api/diagrams/"+id, `{"name":"D `+id+`","data":{"id":"`+id+`"}}`); rec.Code != http.StatusNoContent {
			t.Fatalf("put diagram: %d %s", rec.Code, rec.Body)
		}
	}
	file := call(t, s, "GET", "/api/diagrams/export", "").Body.String()
	s2 := stateServer(t)
	rec := call(t, s2, "POST", "/api/diagrams/import", file)
	var res struct {
		IDs          []string `json:"ids"`
		ObjectsAdded int      `json:"objects_added"`
	}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || len(res.IDs) != 2 || res.ObjectsAdded != 2 {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	var list []state.Diagram
	json.Unmarshal(call(t, s2, "GET", "/api/diagrams?full=1", "").Body.Bytes(), &list)
	if len(list) != 2 {
		t.Errorf("%d diagrams after import, want 2", len(list))
	}
}

func TestFilterTemplateAPI(t *testing.T) {
	s := stateServer(t)
	if rec := call(t, s, "PUT", "/api/filter-templates/bad", `{"name":"x","expr":"Port =="}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid expression accepted: %d", rec.Code)
	}
	if rec := call(t, s, "PUT", "/api/filter-templates/teams", `{"name":"Hide Teams","expr":"Port < 50000"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	rec := call(t, s, "GET", "/api/filter-templates", "")
	if !strings.Contains(rec.Body.String(), `"teams"`) || !strings.Contains(rec.Body.String(), `"no-multicast"`) {
		t.Errorf("list = %s", rec.Body)
	}
}

func TestDeviceAPI(t *testing.T) {
	s := stateServer(t)
	if rec := call(t, s, "PUT", "/api/devices/10.0.0.10", `{"name":"dc-main","extra":["10.0.9.10"]}`); rec.Code != http.StatusNoContent {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	rec := call(t, s, "GET", "/api/devices/10.0.9.10", "")
	var d deviceInfo
	json.Unmarshal(rec.Body.Bytes(), &d)
	if d.Main != "10.0.0.10" || d.Shown != "dc-main" || d.Source != "manual" || !d.HasRecord {
		t.Errorf("info = %+v", d)
	}
	if rec := call(t, s, "DELETE", "/api/devices/10.0.0.10", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if n, ok := s.dir.Name("10.0.0.10"); ok {
		t.Errorf("name still set: %q", n)
	}
	rec = call(t, s, "GET", "/api/networks?window=1h", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"undocumented"`) {
		t.Errorf("networks: %d %s", rec.Code, rec.Body)
	}
}
