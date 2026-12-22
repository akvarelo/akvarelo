package netpath

import (
	"net/netip"
	"testing"
)

func pfx(s ...string) []netip.Prefix {
	out, err := ParsePrefixes(s)
	if err != nil {
		panic(err)
	}
	return out
}

func TestPath(t *testing.T) {
	c := New(pfx("10.50.0.0/24", "10.60.0.0/24"), pfx("10.10.0.0/24", "10.20.0.0/24", "10.60.0.0/24"))
	cases := []struct{ src, dst, want string }{
		{"10.10.0.5", "10.20.0.9", Core},       // core -> core
		{"10.10.0.5", "10.10.0.6", Local},      // same subnet
		{"10.10.0.5", "10.50.0.1", Firewall},   // core -> DMZ on the firewall
		{"10.50.0.1", "10.50.0.2", Local},      // inside the DMZ
		{"10.10.0.5", "10.99.0.1", Core},       // unlisted internal defaults to core
		{"10.10.0.5", "203.0.113.8", Internet}, // out
		{"::ffff:10.50.0.1", "10.20.0.1", Firewall},
		{"fe80::1", "ff02::fb", Local}, // never routed
		{"10.10.0.5", "255.255.255.255", Local},
		{"10.60.0.5", "10.20.0.1", Core}, // core list overrides firewall
	}
	for _, tc := range cases {
		if got := c.Path(tc.src, tc.dst); got != tc.want {
			t.Errorf("Path(%s, %s) = %q, want %q", tc.src, tc.dst, got, tc.want)
		}
	}
	if g := c.Gateway("10.50.0.3"); g != GwFirewall {
		t.Errorf("Gateway = %q", g)
	}
	if g := c.Gateway("203.0.113.1"); g != GwExternal {
		t.Errorf("Gateway = %q", g)
	}
}

func TestNil(t *testing.T) {
	var c *Classifier
	if c.Path("10.0.0.1", "203.0.113.8") != "" || c.Gateway("10.0.0.1") != "" || c.Networks() != 0 {
		t.Fatal("nil classifier must stay silent")
	}
}

func TestParsePrefixes(t *testing.T) {
	p, err := ParsePrefixes([]string{"10.0.0.1", "10.1.0.0/16"})
	if err != nil || p[0].Bits() != 32 || p[1].Bits() != 16 {
		t.Fatalf("%v %v", p, err)
	}
	if _, err := ParsePrefixes([]string{"nope"}); err == nil {
		t.Fatal("want error")
	}
}
