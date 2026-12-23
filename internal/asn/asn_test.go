package asn

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestRangePrefixes(t *testing.T) {
	for _, c := range []struct {
		from, to string
		want     []string
	}{
		{"192.0.2.0", "192.0.2.255", []string{"::ffff:192.0.2.0/120"}},
		{"198.51.100.0", "198.51.100.130", []string{"::ffff:198.51.100.0/121", "::ffff:198.51.100.128/127", "::ffff:198.51.100.130/128"}},
		{"0.0.0.0", "255.255.255.255", []string{"::ffff:0.0.0.0/96"}},
		{"2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", []string{"2001:db8::/32"}},
	} {
		got := rangePrefixes(netip.MustParseAddr(c.from), netip.MustParseAddr(c.to))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s-%s: %v, want %v", c.from, c.to, got, c.want)
		}
	}
}

func TestConvert(t *testing.T) {
	in := "1.0.0.0\t1.0.0.255\t13335\tUS\tCLOUDFLARENET - Cloudflare, Inc.\n" +
		"1.0.1.0\t1.0.3.255\t0\tNone\tNot routed\n" +
		"203.0.113.0\t203.0.113.255\t64500\tCH\tExample Net\n" +
		"2001:db8::\t2001:db8:ffff:ffff:ffff:ffff:ffff:ffff\t13335\tUS\tCLOUDFLARENET - Cloudflare, Inc.\n"
	p, n, count, err := Convert(strings.NewReader(in))
	if err != nil || count != 3 {
		t.Fatal(count, err)
	}
	if want := "prefix,asn\n::ffff:1.0.0.0/120,13335\n::ffff:203.0.113.0/120,64500\n2001:db8::/32,13335\n"; string(p) != want {
		t.Errorf("prefixes:\n%s", p)
	}
	if want := "asn,name\n13335,\"Cloudflare, Inc.\"\n64500,Example Net\n"; string(n) != want {
		t.Errorf("names:\n%s", n)
	}
}
