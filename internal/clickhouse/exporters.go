package clickhouse

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/akvarelo/akvarelo/internal/flow"
)

const seenExportersSQL = `SELECT
  replaceRegexpOne(toString(ExporterAddress), '^::ffff:', '') AS addr,
  any(ExporterName) AS name,
  count() AS flows,
  toUnixTimestamp(max(TimeReceived)) AS last
FROM %s
WHERE TimeReceived >= now() - INTERVAL %d SECOND
GROUP BY ExporterAddress
ORDER BY flows DESC
LIMIT 1000
FORMAT JSONEachRow`

// SeenExporters lists the exporters that sent flows within the last since,
// with the name the flows were stored with.
func (s *Store) SeenExporters(ctx context.Context, since time.Duration) ([]flow.SeenExporter, error) {
	out := []flow.SeenExporter{}
	err := s.query(ctx, fmt.Sprintf(seenExportersSQL, s.cfg.Table, int(since.Seconds())), nil, func(b []byte) error {
		var r struct {
			Addr  string `json:"addr"`
			Name  string `json:"name"`
			Flows uint64 `json:"flows"`
			Last  int64  `json:"last"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		out = append(out, flow.SeenExporter{Addr: r.Addr, Name: r.Name, Flows: r.Flows, Last: time.Unix(r.Last, 0)})
		return nil
	})
	return out, err
}
