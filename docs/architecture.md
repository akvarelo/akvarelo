# Architecture

```mermaid
flowchart LR
  NET["switches, routers, firewalls"] -->|NetFlow / sFlow| AK["collector<br>(goflow2 or Akvorado)"]
  AK --> CH[(ClickHouse)]
  B[Browser] -->|HTTP| AV[Akvarelo]
  AV -->|"flows: read only"| CH
  AV -->|PTR| DNS[(DNS)]
  AV --- DB[(akvarelo.db)]
  AV --- NL[/networks.yaml/]
```

One binary, one container. It reads a flow table, keeps its own
small data in SQLite and serves the web UI and API on one port.

## Data

- **ClickHouse**: the `flows` table, read only for the graph. Large, append-only,
  time-based. Columns as in Akvorado's table (`TimeReceived`,
  `SamplingRate`, `SrcAddr`, `DstAddr`, `SrcPort`, `DstPort`, `Proto`,
  `Bytes`, `Packets`, `ExporterName`, `SrcAS`/`DstAS`, `SrcNetName`, …);
  the tables for goflow2 (`internal/clickhouse/schema.sql`, created by
  `-create-tables`) use the same names.
  Long windows read the hourly sums in `-rollup` (e.g. `flows_1h`). The
  search box and the port filter are turned into a WHERE condition first
  (addresses whose name matches, prefixes of matching networks, address
  text), so ClickHouse sends only rows that can match; Go then filters
  exactly as without it. A name not resolved yet, IPv6 text or a prefix
  load the whole window.
- **Lists in ClickHouse**: `exporter_list` (names and sampling rates, from
  `-exporters`), `asn_prefix_list` and `asn_list` (AS table, loaded weekly).
  Akvarelo writes them, dictionaries read them while flows are stored. In
  tables rather than files, so ClickHouse and Akvarelo share no volume.
- **SQLite** (`-db`): diagrams, custom objects, filter templates, device
  entries (manual names, extra addresses), device services (names for one
  port of one device). Small, edited data.
- **networks.yaml** (`-networks`): the network list, see below.
- **No browser state** besides UI preferences (theme, panel sizes).

## Network list

Edited on the inventory page, stored in `networks.yaml`. Akvarelo applies
it at query time, so a new or renamed network also shows on past flows.
Network attributes on the flow (Akvorado fills them) are the fallback.

```yaml
- prefix: 192.0.2.0/24
  name: Clients-LAN
  role: clients
  site: HQ
  gateway: core          # "core", or the name of a firewall
- prefix: 198.51.100.0/24
  name: DMZ
  role: servers
  site: HQ
  gateway: fw01
```

- Gateway decides the path of a flow: same network → local; both ends on
  `core` → routed (no firewall rules); an end behind a firewall → firewall;
  outside private space → internet. The graph colours edges by
  path and the filter knows `Path`, `SrcGw`, `DstGw`.
- Undocumented networks: private addresses from the flows that no entry
  covers, per /24, so they can be added with one click.
- The file is read again when it changes, so another program may write
  it.
- `-networks-readonly` shows the list without editing it (e.g. when it
  comes from a ConfigMap).

## Interfaces to other tools

Akvarelo works alone. These endpoints let other tools use it; none of them
is needed for Akvarelo itself.

| Endpoint | Used by |
| --- | --- |
| `GET /api/devices` | Akvokluzo (`-names`), to show device names next to addresses |
| `GET /api/state`, `PUT /api/state` | the appliance agent, for configuration export and import |

`/api/state` replaces everything; a proxy in front should keep it away from
browsers (the appliance's Caddy answers 403).

## Access

Akvarelo has no login of its own. In front of it sits a proxy that does
authentication (on the appliance: Caddy with Authelia). When the login
session ends, the proxy answers API calls with a redirect; the web UI then
reloads the page so the login shows.

## Open questions

None at the moment.
