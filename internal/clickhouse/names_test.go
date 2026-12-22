package clickhouse

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolver(t *testing.T) {
	var calls atomic.Int32
	r := newResolver("private")
	r.lookup = func(_ context.Context, addr string) ([]string, error) {
		calls.Add(1)
		if addr == "10.0.0.53" {
			return []string{"DC01.example.com."}, nil
		}
		return nil, errors.New("no PTR")
	}

	// First call queues the lookup and answers "unknown" without blocking.
	if got := r.name("10.0.0.53"); got != "" {
		t.Fatalf("first call should not block, got %q", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for r.name("10.0.0.53") == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := r.name("10.0.0.53"); got != "DC01" {
		t.Fatalf("want DC01, got %q", got)
	}

	// Public, multicast and broadcast addresses are not asked in "private" mode.
	for _, a := range []string{"203.0.113.8", "ff02::fb", "255.255.255.255", "0.0.0.0"} {
		if r.name(a) != "" {
			t.Errorf("%s should not be resolved", a)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Errorf("want exactly one lookup, got %d", n)
	}

	if off := newResolver("off"); off.name("10.0.0.53") != "" {
		t.Error("off must not resolve")
	}
}

func TestShortName(t *testing.T) {
	for in, want := range map[string]string{"DC01.example.com.": "DC01", "host": "host", "a.b": "a"} {
		if got := shortName(in); got != want {
			t.Errorf("shortName(%q) = %q, want %q", in, got, want)
		}
	}
}
