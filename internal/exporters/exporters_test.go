package exporters

import (
	"net/netip"
	"path/filepath"
	"testing"
)

func TestFile(t *testing.T) {
	f := Open(filepath.Join(t.TempDir(), "exporters.yaml"))
	list, err := f.List()
	if err != nil || len(list) != 0 {
		t.Fatalf("missing file: %v %v", list, err)
	}
	a, b := netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.1")
	if err := f.Save([]Exporter{{Addr: a, Name: "fw01"}, {Addr: b, Name: "core01", Sampling: 100}}); err != nil {
		t.Fatal(err)
	}
	list, err = f.List()
	if err != nil || len(list) != 2 || list[0].Addr != b || list[0].Sampling != 100 || list[1].Name != "fw01" {
		t.Fatalf("got %+v %v", list, err)
	}
	if err := f.Save([]Exporter{{Addr: a, Name: "x"}, {Addr: a, Name: "y"}}); err == nil {
		t.Error("duplicate address accepted")
	}
	if err := f.Save([]Exporter{{Addr: a}}); err == nil {
		t.Error("missing name accepted")
	}
}
