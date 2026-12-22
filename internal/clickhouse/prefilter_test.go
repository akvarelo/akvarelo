package clickhouse

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/networks"
)

func TestPrefilter(t *testing.T) {
	s, _ := newStore(t)
	s.noASNames.Store(true)
	s.names = newResolver("off")
	s.names.cache["10.20.10.10"] = nameEntry{name: "DC01", ttl: nameTTL}
	s.Dir = &flow.Directory{}
	s.Dir.Set([]flow.DeviceEntry{{Addr: "10.20.10.11", Name: "dc02", Extra: []string{"10.20.11.11"}}})
	s.Nets = &networks.Live{}
	s.Nets.Set([]networks.Network{{Prefix: netip.MustParsePrefix("10.50.0.0/24"), Name: "DMZ"}})
	ctx := context.Background()

	cases := []struct {
		search string
		port   uint16
		want   []string // substrings of the condition; nil: no condition
	}{
		{search: "dc01", want: []string{"toIPv6('10.20.10.10')"}},
		{search: "DC02", want: []string{"toIPv6('10.20.10.11')", "toIPv6('10.20.11.11')"}},
		{search: "dmz", want: []string{"BETWEEN toIPv6('10.50.0.0') AND toIPv6('10.50.0.255')"}},
		{search: "10.20.30", want: []string{"'.0/24'", "IPv6NumToString(SrcAddr)"}},
		{search: "as64500", want: []string{"concat('as', toString(DstAS))"}},
		{search: "unknown-host"},  // not resolved yet: whole window
		{search: "fe80::1"},       // IPv6 text
		{search: "10.20.30.0/24"}, // a prefix
		{search: "cast"},          // multicast / broadcast groups
		{port: 445, want: []string{"(SrcPort = 445 OR DstPort = 445)"}},
	}
	for _, c := range cases {
		cond, params := s.prefilter(ctx, flow.Query{Search: c.search, Port: c.port})
		if c.want == nil {
			if cond != "" {
				t.Errorf("%q: want no condition, got %s", c.search, cond)
			}
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(cond, w) {
				t.Errorf("%q/%d: condition lacks %q:\n%s", c.search, c.port, w, cond)
			}
		}
		if c.search != "" && params["needle"] != strings.ToLower(c.search) {
			t.Errorf("%q: needle param %q", c.search, params["needle"])
		}
	}

	// With AS names in ClickHouse any text may name a provider.
	s.noASNames.Store(false)
	if cond, _ := s.prefilter(ctx, flow.Query{Search: "dc01"}); cond != "" {
		t.Errorf("with AS names: want no condition, got %s", cond)
	}
}

// The prefilter is part of the cache key and reaches ClickHouse as SQL and
// parameter.
func TestPrefilterQuery(t *testing.T) {
	s, f := newStore(t)
	s.noASNames.Store(true)
	s.names = newResolver("off")
	s.names.cache["10.20.10.10"] = nameEntry{name: "DC01", ttl: nameTTL}
	q := query()
	if _, err := s.Groups(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.body, "{needle:String}") {
		t.Errorf("unfiltered load carries a prefilter:\n%s", f.body)
	}
	q.Search = "dc01"
	if _, err := s.Groups(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if f.queries != 2 || !strings.Contains(f.body, "toIPv6('10.20.10.10')") || f.params["param_needle"] != "dc01" {
		t.Errorf("filtered load: %d queries, needle %q:\n%s", f.queries, f.params["param_needle"], f.body)
	}
}

func TestPrefixRange(t *testing.T) {
	lo, hi := prefixRange(netip.MustParsePrefix("10.50.1.7/23"))
	if lo.String() != "10.50.0.0" || hi.String() != "10.50.1.255" {
		t.Errorf("got %s - %s", lo, hi)
	}
}
