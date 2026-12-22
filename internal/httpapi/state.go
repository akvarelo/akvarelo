package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/akvarelo/akvarelo/internal/filter"
	"github.com/akvarelo/akvarelo/internal/state"
)

// maxBody limits the body of every request but the state import.
const maxBody = 8 << 20

// exportFormat marks a diagram export file.
const exportFormat = "akvarelo-diagram/1"

// exportAllFormat marks a file with every diagram.
const exportAllFormat = "akvarelo-diagrams/1"

func (s *Server) routeState() {
	if s.state == nil {
		return
	}
	s.mux.HandleFunc("GET /api/diagrams", s.handleDiagrams)
	s.mux.HandleFunc("PUT /api/diagrams/{id}", s.handlePutDiagram)
	s.mux.HandleFunc("DELETE /api/diagrams/{id}", s.handleDeleteDiagram)
	s.mux.HandleFunc("GET /api/diagrams/export", s.handleExportDiagrams)
	s.mux.HandleFunc("GET /api/diagrams/{id}/export", s.handleExportDiagram)
	s.mux.HandleFunc("POST /api/diagrams/import", s.handleImportDiagram)
	s.mux.HandleFunc("GET /api/objects", s.handleObjects)
	s.mux.HandleFunc("PUT /api/objects", s.handlePutObjects)
	s.mux.HandleFunc("GET /api/filter-templates", s.handleFilterTemplates)
	s.mux.HandleFunc("PUT /api/filter-templates/{id}", s.handlePutFilterTemplate)
	s.mux.HandleFunc("DELETE /api/filter-templates/{id}", s.handleDeleteFilterTemplate)
	// Whole state for the appliance export; the agent calls these on the
	// internal network (Caddy does not route /api/state).
	s.mux.HandleFunc("GET /api/state", s.handleStateExport)
	s.mux.HandleFunc("PUT /api/state", s.handleStateImport)
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "d" + hex.EncodeToString(b)
}

func (s *Server) handleDiagrams(w http.ResponseWriter, r *http.Request) {
	list, err := s.state.Diagrams(r.Context(), r.URL.Query().Get("full") == "1")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handlePutDiagram(w http.ResponseWriter, r *http.Request) {
	var d state.Diagram
	if !readJSON(w, r, &d) {
		return
	}
	d.ID = r.PathValue("id")
	if err := s.state.PutDiagram(r.Context(), d); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteDiagram(w http.ResponseWriter, r *http.Request) {
	if err := s.state.DeleteDiagram(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// diagramExport is the file a diagram is exported to: the diagram plus the
// custom objects it uses, so it can be imported on another appliance.
type diagramExport struct {
	Format  string            `json:"format"`
	Name    string            `json:"name"`
	Data    json.RawMessage   `json:"data"`
	Objects []json.RawMessage `json:"objects"`
}

// diagramsExport is the file all diagrams are exported to, with every
// custom object.
type diagramsExport struct {
	Format   string            `json:"format"`
	Diagrams []diagramFile     `json:"diagrams"`
	Objects  []json.RawMessage `json:"objects"`
}

type diagramFile struct {
	Name string          `json:"name"`
	Data json.RawMessage `json:"data"`
}

func (s *Server) handleExportDiagrams(w http.ResponseWriter, r *http.Request) {
	list, err := s.state.Diagrams(r.Context(), true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := diagramsExport{Format: exportAllFormat, Diagrams: []diagramFile{}}
	for _, d := range list {
		out.Diagrams = append(out.Diagrams, diagramFile{Name: d.Name, Data: d.Data})
	}
	if out.Objects, err = s.objects(r); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"diagrams-%s.akvarelo.json\"", time.Now().Format("2006-01-02")))
	writeJSON(w, http.StatusOK, out)
}

// objectID reads the id of a custom object document.
func objectID(o json.RawMessage) string {
	var v struct {
		ID string `json:"id"`
	}
	json.Unmarshal(o, &v)
	return v.ID
}

func (s *Server) objects(r *http.Request) ([]json.RawMessage, error) {
	raw, err := s.state.Document(r.Context(), "objects")
	if err != nil {
		return nil, err
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("stored objects: %w", err)
	}
	return list, nil
}

func (s *Server) handleExportDiagram(w http.ResponseWriter, r *http.Request) {
	d, err := s.state.Diagram(r.Context(), r.PathValue("id"))
	if errors.Is(err, state.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var tab struct {
		Members []string `json:"members"`
	}
	json.Unmarshal(d.Data, &tab)
	used := map[string]bool{}
	for _, m := range tab.Members {
		if id, ok := strings.CutPrefix(m, "obj:"); ok {
			used[id] = true
		}
	}
	all, err := s.objects(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := diagramExport{Format: exportFormat, Name: d.Name, Data: d.Data, Objects: []json.RawMessage{}}
	for _, o := range all {
		if used[objectID(o)] {
			out.Objects = append(out.Objects, o)
		}
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fileName(d.Name)+".akvarelo.json"))
	writeJSON(w, http.StatusOK, out)
}

// fileName keeps letters, digits, dash and underscore.
func fileName(s string) string {
	b := strings.Builder{}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			b.WriteRune(c)
		case c == ' ':
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "diagram"
	}
	return b.String()
}

// handleImportDiagram adds the diagrams of an export (one or all) under new
// ids. Objects they bring along are added when no object with the same id exists yet.
func (s *Server) handleImportDiagram(w http.ResponseWriter, r *http.Request) {
	var in struct {
		diagramsExport
		diagramFile // the one diagram of exportFormat
	}
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Format {
	case exportFormat:
		in.Diagrams = []diagramFile{in.diagramFile}
	case exportAllFormat:
	default:
		writeError(w, http.StatusBadRequest, fmt.Errorf("not a diagram export (format %q)", in.Format))
		return
	}
	// The id inside the document must match the new one. Check them all
	// before anything is stored.
	list := make([]state.Diagram, 0, len(in.Diagrams))
	for _, f := range in.Diagrams {
		var data map[string]json.RawMessage
		if err := json.Unmarshal(f.Data, &data); err != nil || data == nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("diagram %q: data is not an object", f.Name))
			return
		}
		d := state.Diagram{ID: newID(), Name: f.Name}
		data["id"], _ = json.Marshal(d.ID)
		data["name"], _ = json.Marshal(d.Name)
		d.Data, _ = json.Marshal(data)
		list = append(list, d)
	}
	all, err := s.objects(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	have := map[string]bool{}
	for _, o := range all {
		have[objectID(o)] = true
	}
	added := 0
	for _, o := range in.Objects {
		if id := objectID(o); id != "" && !have[id] {
			all = append(all, o)
			have[id] = true
			added++
		}
	}
	if added > 0 {
		raw, _ := json.Marshal(all)
		if err := s.state.PutDocument(r.Context(), "objects", raw); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}
	ids := []string{}
	for _, d := range list {
		if err := s.state.PutDiagram(r.Context(), d); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		ids = append(ids, d.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ids": ids, "objects_added": added})
}

func (s *Server) handleObjects(w http.ResponseWriter, r *http.Request) {
	raw, err := s.state.Document(r.Context(), "objects")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if string(raw) == "null" {
		raw = json.RawMessage("[]")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(raw)
}

func (s *Server) handlePutObjects(w http.ResponseWriter, r *http.Request) {
	list := []json.RawMessage{}
	if !readJSON(w, r, &list) {
		return
	}
	body, _ := json.Marshal(list)
	if err := s.state.PutDocument(r.Context(), "objects", body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleFilterTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := s.state.FilterTemplates(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handlePutFilterTemplate(w http.ResponseWriter, r *http.Request) {
	var f state.FilterTemplate
	if !readJSON(w, r, &f) {
		return
	}
	f.ID = r.PathValue("id")
	if _, err := filter.Parse(f.Expr); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.state.PutFilterTemplate(r.Context(), f); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteFilterTemplate(w http.ResponseWriter, r *http.Request) {
	if err := s.state.DeleteFilterTemplate(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleStateExport(w http.ResponseWriter, r *http.Request) {
	d, err := s.state.Export(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handleStateImport(w http.ResponseWriter, r *http.Request) {
	var d state.Dump
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&d); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.state.Import(r.Context(), d); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.LoadDevices(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
