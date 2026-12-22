package demo

import (
	"context"
	"testing"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
)

func window(d time.Duration) flow.Query {
	to := time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)
	return flow.Query{From: to.Add(-d), To: to, Expanded: map[string]bool{}}
}

// TestGenerateIsDeterministic: same minute, same data - otherwise the graph
// jitters on every refresh.
func TestGenerateIsDeterministic(t *testing.T) {
	a, b := New(nil), New(nil)
	const idx = 29_500_000
	ra, rb := a.generate(idx), b.generate(idx)
	if len(ra) != len(rb) || len(ra) == 0 {
		t.Fatalf("lengths differ or empty: %d vs %d", len(ra), len(rb))
	}
	for i := range ra {
		if ra[i] != rb[i] {
			t.Fatalf("record %d differs:\n%+v\n%+v", i, ra[i], rb[i])
		}
	}
	if next := a.generate(idx + 1); len(next) > 0 && next[0] == ra[0] {
		t.Error("adjacent minutes return identical data")
	}
}

// TestScanRespectsWindow checks that no flow outside the window is counted.
func TestScanRespectsWindow(t *testing.T) {
	s := New(nil)
	q := window(10 * time.Minute)
	count := 0
	if err := s.Records(context.Background(), q, func(r flow.Record) {
		count++
		if r.First.Before(q.From) || !r.First.Before(q.To) {
			t.Fatalf("record outside the window: %s", r.First)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no flows generated")
	}
}

// TestAggregateResolution: collapsed yields group keys, expanded yields
// device keys of the same group.
func TestAggregateResolution(t *testing.T) {
	s := New(nil)
	q := window(15 * time.Minute)

	collapsed, err := s.Aggregate(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range collapsed {
		if a.Src.Kind != flow.KindGroup || a.Dst.Kind != flow.KindGroup {
			t.Fatalf("without expanded there must be no devices: %+v", a)
		}
	}

	q.Expanded = map[string]bool{"Server-DC": true}
	expanded, err := s.Aggregate(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range expanded {
		for _, k := range []flow.NodeKey{a.Src, a.Dst} {
			if k.Group == "Server-DC" {
				if k.Kind != flow.KindDevice {
					t.Fatalf("Server-DC must be resolved to devices: %+v", k)
				}
				found = true
			}
		}
	}
	if !found {
		t.Fatal("no edge to Server-DC found")
	}
}

// TestFilters checks the port, search and direction filters.
func TestFilters(t *testing.T) {
	s := New(nil)
	ctx := context.Background()

	q := window(15 * time.Minute)
	q.Port = 445
	aggs, err := s.Aggregate(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(aggs) == 0 {
		t.Fatal("port filter 445 returns nothing")
	}
	for _, a := range aggs {
		if a.Port != 445 {
			t.Fatalf("port filter not applied: %+v", a)
		}
	}

	q = window(15 * time.Minute)
	q.Search = "IoT"
	q.Direction = flow.DirSrc
	aggs, err = s.Aggregate(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(aggs) == 0 {
		t.Fatal("searching IoT as source returns nothing")
	}
	for _, a := range aggs {
		if a.Src.Group != "IoT" {
			t.Fatalf("dir=src not applied: %+v", a.Src)
		}
	}
}

// TestAutoGroupFallback: the unnamed management network must show up as a
// /24, named networks under their name.
func TestAutoGroupFallback(t *testing.T) {
	s := New(nil)
	groups, err := s.Groups(context.Background(), window(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]flow.GroupInfo{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	auto, ok := byName["10.20.50.0/24"]
	if !ok || !auto.Auto {
		t.Fatalf("unnamed network missing or not marked auto: %+v", auto)
	}
	named, ok := byName["Server-DC"]
	if !ok || named.Auto {
		t.Fatalf("named network is wrong: %+v", named)
	}
	if named.Devices < 5 {
		t.Errorf("Server-DC should have several devices, has %d", named.Devices)
	}
}

// TestServicePeersCountsDevices: peers are counted at address level, even
// when the other side is drawn collapsed.
func TestServicePeersCountsDevices(t *testing.T) {
	s := New(nil)
	q := window(30 * time.Minute)
	q.Expanded = map[string]bool{"Server-DC": true}
	counts, err := s.ServicePeers(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	var dnsPeers int
	for _, c := range counts {
		if c.Addr == "10.20.10.10" && c.Port == 53 {
			dnsPeers = c.Peers
		}
	}
	if dnsPeers < 10 {
		t.Fatalf("dc01 should serve DNS to many clients, counted: %d", dnsPeers)
	}
}

// TestDevicesOfGroup returns only devices of the requested group.
func TestDevicesOfGroup(t *testing.T) {
	s := New(nil)
	devs, err := s.Devices(context.Background(), window(30*time.Minute), map[string]bool{"IoT": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) < 10 {
		t.Fatalf("IoT should have many cameras, has %d", len(devs))
	}
	for _, d := range devs {
		if d.Group != "IoT" {
			t.Fatalf("foreign device in the group: %+v", d)
		}
	}
}

// TestSamplingScalesUp: large windows are sampled but must not look smaller
// than short ones.
func TestSamplingScalesUp(t *testing.T) {
	s := New(nil)
	ctx := context.Background()

	small, err := s.Aggregate(ctx, window(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	big, err := s.Aggregate(ctx, window(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	sum := func(as []flow.Agg) uint64 {
		var t uint64
		for _, a := range as {
			t += a.Bytes
		}
		return t
	}
	if sum(big) <= sum(small) {
		t.Fatalf("24h (%d) must yield more bytes than 1h (%d)", sum(big), sum(small))
	}
}

// TestGroupAttributes: role and site travel from the network list onto the
// group, unnamed networks stay empty.
func TestGroupAttributes(t *testing.T) {
	groups, err := New(nil).Groups(context.Background(), window(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]flow.GroupInfo{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	if g := byName["Server-DC"]; g.Site != "HQ" || g.Role != "servers" {
		t.Errorf("Server-DC: site=%q role=%q", g.Site, g.Role)
	}
	if g := byName["IoT"]; g.Site != "Workshop" {
		t.Errorf("IoT should sit at the second site, has %q", g.Site)
	}
	if g := byName["10.20.50.0/24"]; g.Site != "" || g.Role != "" {
		t.Errorf("an unnamed network must not carry attributes: %+v", g)
	}
}
