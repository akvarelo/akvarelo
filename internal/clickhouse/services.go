package clickhouse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
)

const maxCandidates = 50

// A port above 32768 looks like a service when several clients use it, each
// from many ports of its own. A client that happens to use one port towards
// several servers has only one such port per server; a port scan as well.
// Port 65535 stands for "some client port" in the hourly sums.
const candidatesSQL = `SELECT IPv6NumToString(addr) AS addr, proto, port,
  uniqExact(peer) AS clients, sum(flows) AS flows, sum(bytes) AS bytes
FROM (
  SELECT SrcAddr AS addr, SrcPort AS port, DstAddr AS peer, DstPort AS peer_port, Proto AS proto,
    %[1]s AS flows, sum(Bytes * SamplingRate) AS bytes
  FROM %[2]s
  WHERE TimeReceived >= now() - INTERVAL %[3]d SECOND AND Proto IN (6, 17)
    AND SrcPort BETWEEN 32768 AND 65534 AND (DstPort = 0 OR DstPort >= 32768)
  GROUP BY addr, port, peer, peer_port, proto
  UNION ALL
  SELECT DstAddr AS addr, DstPort AS port, SrcAddr AS peer, SrcPort AS peer_port, Proto AS proto,
    %[1]s AS flows, sum(Bytes * SamplingRate) AS bytes
  FROM %[2]s
  WHERE TimeReceived >= now() - INTERVAL %[3]d SECOND AND Proto IN (6, 17)
    AND DstPort BETWEEN 32768 AND 65534 AND (SrcPort = 0 OR SrcPort >= 32768)
  GROUP BY addr, port, peer, peer_port, proto
)
GROUP BY addr, port, proto
HAVING clients >= 3 AND uniqExact(peer, peer_port) >= 3 * clients
ORDER BY clients DESC, flows DESC
LIMIT 1000
FORMAT JSONEachRow`

// Which of the addresses answer on a port that explains their high ports:
// 1434/udp is the SQL Server Browser, 135/tcp the RPC endpoint mapper.
const hintsSQL = `SELECT IPv6NumToString(SrcAddr) AS addr, SrcPort AS port
FROM %s
WHERE TimeReceived >= now() - INTERVAL %d SECOND
  AND ((Proto = 17 AND SrcPort = 1434) OR (Proto = 6 AND SrcPort = 135))
  AND SrcAddr IN (%s)
GROUP BY addr, port
HAVING %s >= 3
FORMAT JSONEachRow`

// ServiceCandidates lists high ports of internal devices that look like a
// service and have no name yet.
func (s *Store) ServiceCandidates(ctx context.Context, since time.Duration) ([]flow.ServiceCandidate, error) {
	table, flows := s.cfg.Table, "count()"
	if s.cfg.Rollup != "" && !s.noRollup.Load() {
		table, flows = s.cfg.Rollup, "sum(Flows)"
	}
	out, err := s.candidates(ctx, table, flows, since)
	if err != nil && table != s.cfg.Table && strings.Contains(err.Error(), "UNKNOWN_TABLE") {
		s.noRollup.Store(true)
		return s.candidates(ctx, s.cfg.Table, "count()", since)
	}
	return out, err
}

func (s *Store) candidates(ctx context.Context, table, flows string, since time.Duration) ([]flow.ServiceCandidate, error) {
	secs := int(since.Seconds())
	out := []flow.ServiceCandidate{}
	at := map[string]bool{}
	err := s.query(ctx, fmt.Sprintf(candidatesSQL, flows, table, secs), nil, func(b []byte) error {
		var r struct {
			Addr    string `json:"addr"`
			Proto   uint8  `json:"proto"`
			Port    uint16 `json:"port"`
			Clients int    `json:"clients"`
			Flows   uint64 `json:"flows"`
			Bytes   uint64 `json:"bytes"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		addr, proto := unmap(r.Addr), protoName(r.Proto)
		_, known := s.services[int(r.Port)]
		_, named := s.Dir.Service(addr, proto, r.Port)
		if known || named || len(out) >= maxCandidates || !flow.IsInternal(addr) || flow.SpecialGroup(addr) != "" {
			return nil
		}
		out = append(out, flow.ServiceCandidate{Addr: addr, Name: s.DeviceName(addr), Proto: proto, Port: r.Port,
			Clients: r.Clients, Flows: r.Flows, Bytes: r.Bytes})
		at[addr] = true
		return nil
	})
	if err != nil || len(out) == 0 {
		return out, err
	}

	list := make([]string, 0, len(at))
	for a := range at {
		if p, err := netip.ParseAddr(a); err == nil {
			list = append(list, "toIPv6('"+p.String()+"')")
		}
	}
	answers := map[string]map[uint16]bool{}
	err = s.query(ctx, fmt.Sprintf(hintsSQL, table, secs, strings.Join(list, ", "), flows), nil, func(b []byte) error {
		var r struct {
			Addr string `json:"addr"`
			Port uint16 `json:"port"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		a := unmap(r.Addr)
		if answers[a] == nil {
			answers[a] = map[uint16]bool{}
		}
		answers[a][r.Port] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		c := &out[i]
		if c.Proto == "tcp" {
			c.Guess, c.Reason = guess(c.Port, answers[c.Addr])
		}
	}
	return out, nil
}

// guess names a high TCP port by what else the device answers on. Windows
// gives its own RPC services the first dynamic ports, from 49664 on (49152
// before Windows 10).
func guess(port uint16, answers map[uint16]bool) (name, reason string) {
	firstRPC := (port >= 49152 && port < 49200) || (port >= 49664 && port < 49720)
	switch {
	case answers[135] && firstRPC:
		return "RPC", "answers on 135/tcp (RPC endpoint mapper), and Windows starts its RPC services on these ports"
	case answers[1434]:
		return "MSSQL", "answers on 1434/udp (SQL Server Browser)"
	case answers[135] && port >= 49152:
		return "RPC", "answers on 135/tcp (RPC endpoint mapper)"
	}
	return "", ""
}
