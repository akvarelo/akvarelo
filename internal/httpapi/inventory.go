package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/akvarelo/akvarelo/internal/exporters"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/networks"
)

// nameSource is implemented by the stores: where a device name comes from.
type nameSource interface {
	NameInfo(addr string) (name, source string, at time.Time)
}

// forgetter is implemented by stores that cache windows.
type forgetter interface{ Forget() }

func (s *Server) routeInventory() {
	s.mux.HandleFunc("GET /api/networks", s.handleNetworks)
	s.mux.HandleFunc("PUT /api/networks", s.handlePutNetworks)
	s.mux.HandleFunc("GET /api/exporters", s.handleExporters)
	s.mux.HandleFunc("PUT /api/exporters", s.handlePutExporters)
	if s.state == nil {
		return
	}
	s.mux.HandleFunc("GET /api/device-services", s.handleDeviceServices)
	s.mux.HandleFunc("PUT /api/device-services", s.handlePutDeviceServices)
	s.mux.HandleFunc("GET /api/device-services/candidates", s.handleServiceCandidates)
	s.mux.HandleFunc("GET /api/devices", s.handleDevices)
	s.mux.HandleFunc("GET /api/devices/{addr}", s.handleDevice)
	s.mux.HandleFunc("PUT /api/devices/{addr}", s.handlePutDevice)
	s.mux.HandleFunc("DELETE /api/devices/{addr}", s.handleDeleteDevice)
}

// LoadDevices fills the directory from the state database. Called at start
// and after every change.
func (s *Server) LoadDevices(ctx context.Context) error {
	if s.state == nil || s.dir == nil {
		return nil
	}
	list, err := s.state.Devices(ctx)
	if err != nil {
		return err
	}
	services, err := s.state.DeviceServices(ctx)
	if err != nil {
		return err
	}
	s.dir.Set(list, services...)
	if f, ok := s.store.(forgetter); ok {
		f.Forget()
	}
	return nil
}

// handleNetworks returns the network list and the private /24s seen in the
// window that it does not cover.
func (s *Server) handleNetworks(w http.ResponseWriter, r *http.Request) {
	q, err := s.parseQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var convs []flow.Conversation
	if cs, ok := s.store.(flow.ConversationSource); ok {
		if convs, err = cs.Conversations(r.Context(), q); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
	}
	var list []networks.Network
	if s.networks != nil {
		list = s.networks()
	}
	if list == nil {
		list = []networks.Network{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"networks":     list,
		"editable":     s.saveNetworks != nil,
		"undocumented": networks.Undocumented(convs, list),
	})
}

// handlePutNetworks replaces the network list and returns it.
func (s *Server) handlePutNetworks(w http.ResponseWriter, r *http.Request) {
	if s.saveNetworks == nil {
		writeError(w, http.StatusForbidden, errors.New("the network list is read-only here"))
		return
	}
	var list []networks.Network
	if !readJSON(w, r, &list) {
		return
	}
	if err := s.saveNetworks(list); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if list == nil {
		list = []networks.Network{}
	}
	writeJSON(w, http.StatusOK, list)
}

// handleExporters returns the exporter list and the exporters that sent
// flows in the last 24 hours. managed false: no list here (the UI hides
// the section).
func (s *Server) handleExporters(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"managed": s.exporters != nil, "exporters": []exporters.Exporter{}, "seen": []flow.SeenExporter{}}
	if s.exporters != nil {
		list, err := s.exporters.List()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out["exporters"] = list
	}
	if src, ok := s.store.(flow.ExporterSource); ok {
		seen, err := src.SeenExporters(r.Context(), 24*time.Hour)
		if err != nil {
			out["seen_error"] = err.Error()
		} else {
			out["seen"] = seen
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePutExporters replaces the exporter list and returns it.
func (s *Server) handlePutExporters(w http.ResponseWriter, r *http.Request) {
	if s.exporters == nil {
		writeError(w, http.StatusForbidden, errors.New("no exporter list here (-exporters)"))
		return
	}
	var list []exporters.Exporter
	if !readJSON(w, r, &list) {
		return
	}
	if err := s.exporters.Save(list); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	list, err := s.exporters.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// namedService is a device service as the UI shows it.
type namedService struct {
	flow.DeviceService
	Device string `json:"device"` // name of the device, "" when unknown
}

func (s *Server) handleDeviceServices(w http.ResponseWriter, r *http.Request) {
	list, err := s.state.DeviceServices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]namedService, 0, len(list))
	for _, v := range list {
		n := namedService{DeviceService: v}
		if ns, ok := s.store.(nameSource); ok {
			n.Device, _, _ = ns.NameInfo(s.dir.Main(v.Addr))
		}
		out = append(out, n)
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePutDeviceServices replaces the list and returns it.
func (s *Server) handlePutDeviceServices(w http.ResponseWriter, r *http.Request) {
	var list []flow.DeviceService
	if !readJSON(w, r, &list) {
		return
	}
	if err := s.state.PutDeviceServices(r.Context(), list); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.LoadDevices(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.handleDeviceServices(w, r)
}

// handleServiceCandidates lists high ports of the last 24 hours that look
// like services without a name.
func (s *Server) handleServiceCandidates(w http.ResponseWriter, r *http.Request) {
	out := []flow.ServiceCandidate{}
	if f, ok := s.store.(flow.ServiceFinder); ok {
		var err error
		if out, err = f.ServiceCandidates(r.Context(), 24*time.Hour); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// deviceInfo is one device as the UI shows it.
type deviceInfo struct {
	flow.DeviceEntry
	Main      string    `json:"main,omitempty"` // set when addr is an extra address
	Shown     string    `json:"shown"`          // the name in use
	Source    string    `json:"source"`         // manual, ptr, demo or ""
	PTRAt     time.Time `json:"ptr_at,omitzero"`
	HasRecord bool      `json:"has_entry"`
}

func (s *Server) info(addr string, entries []flow.DeviceEntry) deviceInfo {
	d := deviceInfo{DeviceEntry: flow.DeviceEntry{Addr: addr}}
	main := s.dir.Main(addr)
	if main != addr {
		d.Main = main
	}
	for _, e := range entries {
		if e.Addr == main {
			d.DeviceEntry = e
			d.HasRecord = true
		}
	}
	if ns, ok := s.store.(nameSource); ok {
		d.Shown, d.Source, d.PTRAt = ns.NameInfo(main)
	}
	return d
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	list, err := s.state.Devices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]deviceInfo, 0, len(list))
	for _, e := range list {
		out = append(out, s.info(e.Addr, list))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDevice(w http.ResponseWriter, r *http.Request) {
	a, err := netip.ParseAddr(r.PathValue("addr"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	list, err := s.state.Devices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.info(a.Unmap().String(), list))
}

func (s *Server) handlePutDevice(w http.ResponseWriter, r *http.Request) {
	var e flow.DeviceEntry
	if !readJSON(w, r, &e) {
		return
	}
	e.Addr = r.PathValue("addr")
	if err := s.state.PutDevice(r.Context(), e); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.LoadDevices(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.state.DeleteDevice(r.Context(), r.PathValue("addr")); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.LoadDevices(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
