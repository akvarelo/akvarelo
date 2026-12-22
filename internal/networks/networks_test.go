package networks

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/netpath"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if list, err := Load(filepath.Join(dir, "missing.yaml")); err != nil || list != nil {
		t.Fatalf("missing file: %v, %v", list, err)
	}
	p := filepath.Join(dir, "networks.yaml")
	os.WriteFile(p, []byte(`
- prefix: 10.20.0.0/24
  name: Clients
  role: clients
  site: HQ
  gateway: core
- prefix: 10.50.0.0/24
  name: DMZ
  gateway: fw01
`), 0o644)
	list, err := Load(p)
	if err != nil || len(list) != 2 || list[1].Gateway != "fw01" || list[0].Prefix.Bits() != 24 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	c := Classifier(list)
	if got := c.Path("10.20.0.5", "10.50.0.9"); got != netpath.Firewall {
		t.Errorf("path = %q", got)
	}

	for _, bad := range []string{
		"- prefix: 10.0.0.1/24\n  name: x\n",
		"- prefix: 10.0.0.0/24\n",
		"- prefix: 10.0.0.0/24\n  name: a\n- prefix: 10.0.0.0/24\n  name: b\n",
		"- prefix: nonsense\n  name: a\n",
	} {
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := Load(p); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSave(t *testing.T) {
	p := filepath.Join(t.TempDir(), "networks.yaml")
	var got []Network
	f, err := Watch(p, time.Hour, func(l []Network) { got = l }, nil)
	if err != nil {
		t.Fatal(err)
	}
	list := []Network{{Prefix: netip.MustParsePrefix("10.30.0.0/24"), Name: "Servers", Gateway: "fw01"}}
	if err := f.Save(list); err != nil {
		t.Fatal(err)
	}
	if len(f.List()) != 1 || len(got) != 1 || got[0].Gateway != "fw01" {
		t.Errorf("after save: %+v / %+v", f.List(), got)
	}
	if err := f.Save(append(list, list[0])); err == nil {
		t.Error("duplicate accepted")
	}
	if l, _ := Load(p); len(l) != 1 {
		t.Errorf("file holds %+v", l)
	}
}

func TestUndocumented(t *testing.T) {
	now := time.Now()
	list := []Network{{Name: "Clients"}}
	list[0].Prefix.UnmarshalText([]byte("10.20.0.0/16"))
	convs := []flow.Conversation{
		{SrcAddr: "10.20.1.5", DstAddr: "10.99.0.7", Bytes: 100, LastSeen: now},
		{SrcAddr: "10.99.0.8", DstAddr: "203.0.113.8", Bytes: 50, LastSeen: now.Add(-time.Hour)},
		{SrcAddr: "::ffff:192.168.5.1", DstAddr: "224.0.0.251", Bytes: 10, LastSeen: now},
	}
	got := Undocumented(convs, list)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Prefix.String() != "10.99.0.0/24" || got[0].Devices != 2 || got[0].Bytes != 150 || !got[0].LastSeen.Equal(now) {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Prefix.String() != "192.168.5.0/24" {
		t.Errorf("second = %+v", got[1])
	}
}
