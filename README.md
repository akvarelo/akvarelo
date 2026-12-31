<img src="assets/logo.svg" width="72" align="right" alt="">

# Akvarelo

See which devices on your network actually talk to each other: an interactive
dependency graph over NetFlow data in ClickHouse. Single Go binary.

![Akvarelo with demo data: the site HQ is open, Workshop is collapsed](assets/screenshot.png)

> An evening vibe-coding project. I could not find a tool that does this, so
> I built one. **Every line of code in this repository was written by Claude
> Code.** The flows come straight out of ClickHouse, where a collector puts
> them: the appliance's (goflow2, Kafka, ClickHouse) or
> [Akvorado](https://github.com/akvorado/akvorado).

Akvarelo is one of three separate projects that work together but do not
need each other:

| Project | Does | Needs |
| --- | --- | --- |
| **Akvarelo** (this one) | NetFlow graph, diagrams, device names, network list | ClickHouse with a `flows` table |
| [Akvokluzo](https://github.com/akvarelo/akvokluzo) | firewall rules checked against syslog, hits, what-if | ClickHouse; NetFlow optional |
| [Appliance](https://github.com/akvarelo/appliance) | Flatcar VM with the flow collector, both tools, Caddy and Authelia | – |

Each tool is one container and runs on its own: on the appliance, on a
Docker host or in Kubernetes.

## How it fits together

```mermaid
flowchart LR
  R["Routers, switches"] -->|NetFlow / sFlow| A["collector<br>(goflow2 or Akvorado)"]
  A -->|writes flows| C[(ClickHouse)]
  K[Akvarelo] -->|SQL| C
  B[Browser] -->|HTTP| K
  K -.->|-demo| D[Demo generator]

  style K stroke-width:2px
```

The graph only reads: Akvarelo aggregates the flows and serves the UI that
draws them. With goflow2 as collector it also looks after the database: it
creates the tables and keeps exporter names and AS numbers in them (see
[Running it](#running-it)). A database that Akvorado filled stays as it is.
Its own data (diagrams, objects, filter templates, device names) sits in one SQLite
file.

## Network connections

```mermaid
flowchart LR
  E["Flow exporters"] -->|"2055, 4739, 6343/udp"| O["collector"]
  O --> C[(ClickHouse)]
  B[Browser] -->|"8080/tcp"| K[Akvarelo]
  K -->|"8123/tcp"| C
  K -->|"53/udp+tcp"| D["DNS server"]
  K -->|"443/tcp, weekly"| I["iptoasn.com<br>(internet)"]
```

| From | To | Port | For |
| --- | --- | --- | --- |
| browser or reverse proxy | Akvarelo | 8080/tcp | web UI (`-listen`) |
| Akvarelo | ClickHouse | 8123/tcp | flows |
| Akvarelo | DNS server | 53/udp, 53/tcp | device names from PTR records |
| flow exporters | collector | 2055, 4739, 6343/udp | NetFlow, IPFIX, sFlow; the ports of the appliance |

**Internet: outgoing rules**

| From | To | Port | For |
| --- | --- | --- | --- |
| Akvarelo | `iptoasn.com` | 443/tcp | table of AS numbers and names, weekly; only into tables made with `-create-tables`. `HTTPS_PROXY` is used, `-asn-url=` turns it off |

Without it public addresses carry no provider name. Nothing on the internet
needs to reach Akvarelo. All rules of the appliance:
[network.md](https://github.com/akvarelo/appliance/blob/main/docs/network.md).

## Quick start

```bash
nix develop                      # Go toolchain, gopls, golangci-lint
go run ./cmd/akvarelo -demo      # http://localhost:8080
```

Working on the frontend? Serve it from disk, otherwise the binary hands out
its embedded copy and your edits do nothing:

```bash
go run ./cmd/akvarelo -demo -web ./web
```

With Podman:

```bash
podman build -t akvarelo:dev .
podman run --rm -p 8080:8080 akvarelo:dev -demo
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `-demo` | `true` | use demo data instead of ClickHouse |
| `-config` | – | path to the YAML configuration |
| `-listen` | `:8080` | listen address, overrides the configuration |
| `-web` | – | serve the frontend from disk instead of the binary |
| `-db` | `akvarelo.db` | SQLite file for diagrams, custom objects, filter templates, device entries and device services |
| `-networks` | `networks.yaml` | network list: name, role, site and gateway per prefix (see `docs/architecture.md`) |
| `-networks-readonly` | `false` | show the network list without editing it |
| `-exporters` | – | exporter list (`exporters.yaml`: address, name, sampling rate) to edit in the settings; new flows are stored with these names (tables of `-create-tables`) |
| `-create-tables` | – | Kafka address (`host:port`) where goflow2 writes its flows: create or update the ClickHouse tables for them and exit |
| `-asn-url` | `iptoasn.com`'s table | where the AS table is loaded from, weekly; empty: never |
| `-home` | – | URL of a launcher with all tools (on the appliance `/`), shown as an apps icon in the header |
| `-logout` | – | logout URL of the login proxy in front (on the appliance `/auth/logout`), shown as a button in the header |
| `-clickhouse` | – | ClickHouse HTTP address, overrides the configuration |
| `-rollup` | – | table of hourly sums (e.g. `flows_1h` on the appliance) for windows of 6 h and more; missing: raw flows |
| `-log-level` | `info` | `debug`, `info`, `warn`, `error` |
| `-version` | – | print the version and exit |

## Running it

One container, one port, one replica: its data is a SQLite file, keep `/data`
on a volume. Ready to use in [`deploy/`](deploy):

| File | Starts |
| --- | --- |
| [`compose.yaml`](deploy/compose.yaml) | Akvarelo with goflow2, Kafka and ClickHouse on one Docker host |
| [`kubernetes.yaml`](deploy/kubernetes.yaml) | Akvarelo and goflow2 in a cluster that has Kafka and ClickHouse |

**With goflow2:** `-create-tables=kafka:9092` creates the tables and exits;
run it before each start (job or init container), it does nothing when they
are current. Akvarelo then keeps the exporter names and the AS table in them.

**With Akvorado:** point `-clickhouse` at its database and leave
`-create-tables` out; it refuses to touch a `flows` table it did not create.

**Login:** Akvarelo has none of its own. Put it behind a proxy that
does authentication (Authelia, oauth2-proxy, an Ingress with either). The
buttons for all apps and logging out appear only with `-home` and `-logout`.

## Status

Graph, diagrams, device names and the network list run on ClickHouse data.
Plan and milestones: [docs/project.md](docs/project.md).

## What it shows

```mermaid
flowchart TB
  subgraph internet["Internet ring"]
    subgraph internal["Internal ring (RFC 1918)"]
      subgraph hq["Site bubble: HQ"]
        subgraph role["Role bubble: servers"]
          sd["Server-DC (expanded)"]
        se["Server-Edge"]
        end
        co["Clients-Office"]
      end
      subgraph ws["Site bubble: Workshop"]
        iot["IoT"]
      end
    end
    ext["203.0.113.8"]
  end

  sd --- dc01(("dc01"))
  sd --- dc02(("dc02"))
```

* **Groups** are the names from the network list. Without one, the /24 is used instead
  and the group is drawn dashed. Click a group to expand it into its devices.
* **Paths** (optional): the line colour shows whether a flow passes the
  firewall, is routed without one, or goes to the internet. It comes from the
  `gateway` of the network list; without any, lines stay uncoloured and the
  filter does not offer `Path`.
* **Public addresses** are grouped by autonomous system (AS number and name
  from the flows, or from the `asn_prefixes` / `asns` dictionaries). Every AS is one node,
  the largest by bytes closest to the networks; addresses without a known AS
  share the node `unknown AS`. A click opens a node into its addresses.
* **One connection**: a click on a line fades everything else, and the flow
  table shows only its flows. "Show flows in the table" in the context menu
  does the same for a node, and opens the table.
* **A subnet with a single active device** is drawn as that device. A group
  with one member is not a group. Providers are the exception, their name says
  more than the address.
* **Rings** put private address space inside and everything else on an
  `Internet` ring outside.
* **Bubbles** group networks inside the internal ring by the `site` and
  `role` of the network list — optionally nested, roles inside sites. Bubbles that
  would hold one network are dropped again. The outer bubbles start
  collapsed: one node with the number of devices and all connections merged.
  Click opens it; double-click or the context menu closes it again. A search
  or filter opens all of them.
* **Edges** are directed and summed over all ports. Width is logarithmic in
  bytes, the label names the largest service, and labels appear once per
  bundle rather than once per edge.
* **Roles** are a heuristic: a device that was reached on a fixed port by at
  least `role_min_peers` distinct addresses counts as a server.
* **Services** come from the port table, or from a name entered for one port
  of one device (Settings, Device services), e.g. a SQL Server instance on
  50421. Such a name also tells which end is the server. TCP and UDP with
  neither end on a named port or one below 32768 is shown as `tcp/high`;
  the settings list high ports that several clients use, to be named.
* **The flow table** below the graph follows the same filters. Group by
  device, subnet or whatever the graph has open; toggle columns; export CSV.

The client decides which groups are open and sends that along; the **server**
resolves the edges. That is what keeps the byte sums correct for any mix of
open and collapsed groups.

## Advanced filter

The sidebar fields cover the common case. Behind **Advanced filter** sits an
expression language for everything else. `Ctrl+Enter` applies it to the graph,
the table and the CSV export at once.

Two dialects, one parser — both lines mean the same thing:

```
tcp.dstport == 445 && ip.src == 192.0.2.0/24        Wireshark
Port = 445 AND SrcAddr IN 192.0.2.0/24              Akvorado / SQL
```

| | |
| --- | --- |
| Fields | `SrcAddr` `DstAddr` `SrcName` `DstName` `SrcGroup` `DstGroup` `SrcSite` `DstSite` `SrcRole` `DstRole` `SrcScope` `DstScope` `SrcGw` `DstGw` `Path` `SrcAS` `DstAS` `Exporter` `Port` `Proto` `Service` `Bytes` |
| Either end | `Addr` `Name` `Group` `Site` `Role` `Scope` `Gw` `AS` — match source *or* destination |
| Equality | `=` `==` `eq` · `!=` `ne` |
| Ordering | `<` `>` `<=` `>=` · `lt` `gt` `le` `ge` — numbers only |
| Membership | `IN (a, b)` · `in {a, b}` · `NOT IN` |
| Substring | `contains "dc"` · `LIKE "dc%"` |
| Logic | `AND` `&&` · `OR` `\|\|` · `NOT` `!` · parentheses |
| Addresses | take a prefix: `ip.src == 192.0.2.0/24` |

Names and values are case-insensitive. Aliases cover Akvorado's column names
(`DstPort`, `SrcNetName`, `SrcNetSite`, `SrcNetRole`) and Wireshark's
(`ip.src`, `ip.addr`, `tcp.dstport`, `udp.port`, `frame.len`). Fields that
flow records do not carry — `tcp.srcport`, `eth.addr`, `tcp.flags` — say so
explicitly.

**Build filter …** below the field puts conditions together with suggestions
from the flows, and any filter can be saved as a template.

Two deliberate differences from Wireshark:

* `tcp.dstport == 53` carries its protocol and will not match DNS over UDP.
  Plain `Port = 53` matches both.
* `ip.addr != 192.0.2.1` means **neither end** is that address, rather than
  Wireshark's "some address field differs", which is true for nearly every
  packet.

Only whitelisted field names are accepted and every value becomes a bound
parameter, so this is not an SQL passthrough. The grammar is Akvarelo's own:
Akvorado is AGPL-3.0, and importing its parser would place this project under
the AGPL too.

## Configuration

`config.example.yaml` lists every value; all of them are optional. The
`services` section extends the built-in port table rather than replacing it.
Names for a port of a single device belong in the web UI.

```yaml
listen: ":8080"
clickhouse:
  addr: "clickhouse:8123"    # HTTP interface
  database: "default"
  username: "akvarelo"
graph:
  default_window: 1h
  max_window: 336h
  rings: scope         # scope | off
  clusters: site       # site | role | site-role | none
  role_min_peers: 3
services:
  8006: "Proxmox"
```

## API

| Endpoint | Purpose |
| --- | --- |
| `GET /api/graph` | the graph at the requested resolution |
| `GET /api/group/{name}` | subgraph of one group |
| `GET /api/flows` | aggregated flow table |
| `GET /api/flows.csv` | the same rows as CSV |
| `GET /api/services` | port-to-service table, with the device services |
| `GET`, `PUT /api/device-services` | names for ports of single devices |
| `GET /api/device-services/candidates` | high ports of the last 24 h that look like a service |
| `GET /api/filter/fields` | fields the advanced filter accepts |
| `GET`, `PUT /api/networks` | network list and undocumented private /24s |
| `GET`, `PUT /api/exporters` | exporter list (`-exporters`) and the exporters seen in the last 24 h |
| `GET /api/devices` | device names (manual, PTR) and extra addresses |
| `GET`, `PUT`, `DELETE /api/devices/{addr}` | one device entry |
| `GET /api/diagrams`, `PUT`, `DELETE /api/diagrams/{id}` | communication diagrams |
| `GET /api/diagrams/{id}/export`, `GET /api/diagrams/export`, `POST /api/diagrams/import` | diagrams as files |
| `GET`, `PUT /api/objects` | custom objects of the diagrams |
| `GET /api/filter-templates`, `PUT`, `DELETE /api/filter-templates/{id}` | saved filters |
| `GET`, `PUT /api/state` | whole state, for backup and restore |
| `GET /api/health` | status, mode, version |

Common parameters: `window` (`15m` … `336h`) or explicit `from`/`to`, `q`,
`dir` (`any`/`src`/`dst`), `port`, `filter`, `expanded`, `rings`, `cluster`.
The flow table adds `by` (`device`/`group`/`view`), `limit` and, for CSV,
`cols`.

```bash
curl 'localhost:8080/api/graph?window=1h&expanded=Server-DC&port=SMB' | jq .meta
```

The UI mirrors its state into the URL, so a view can be shared:
`http://localhost:8080/?q=nvr01&dir=src&expanded=IoT&cluster=site-role`

## Development

```bash
nix develop
go test ./...
golangci-lint run ./...
nix build                # static binary in ./result/bin/akvarelo
```

```
cmd/akvarelo/         main, flags, shutdown
internal/config/      YAML configuration and the service table
internal/filter/      advanced filter: lexer, parser, evaluator, SQL
internal/flow/        core types, Store interface, shared queries (Reader), graph builder
internal/clickhouse/  Store over the flows table, reverse DNS
internal/demo/        topology and flow generator (-demo)
internal/networks/    network list, undocumented networks
internal/netpath/     path of a flow: local, routed, firewall, internet
internal/state/       SQLite: diagrams, objects, filter templates, devices
internal/httpapi/     routes, query parsing, JSON and CSV
web/                  frontend, embedded into the binary
```

`flow.Store` is the seam to the data: the demo generator and ClickHouse
implement it; builder, API and UI do not care which. Both only fetch
aggregated records; `flow.Reader` answers the rest from them, so demo and
ClickHouse cannot drift apart:

| Method | Answers |
| --- | --- |
| `Aggregate` | bytes, packets and flows per source, destination and port |
| `Groups` | the groups and their number of devices |
| `Devices` | the devices of a group |
| `ServicePeers` | how many peers reach a device on a port (server or client) |
| `GroupsWithDevice` | the groups a search term matches |

The shared look (`kit.css`, `kit.js`) comes from the Go module
[webkit](https://github.com/akvarelo/webkit) and is embedded too.

`go test ./...` also opens every page in a headless Chromium (light, dark,
two window sizes) when one is in `PATH`; without it these tests are skipped.

GitHub runs these tests and `govulncheck` on every push. A tag `v1.2.3` also
builds the container image and publishes it as
`ghcr.io/akvarelo/akvarelo:1.2.3` (linux/amd64).

Frontend libraries live in `web/vendor/` and are committed, so the binary
pulls nothing from a CDN at runtime. Go modules are downloaded at build time
(`go.sum` pins them); the Nix build pins them with `vendorHash`.

In demo mode, windows beyond twelve hours are sampled and scaled up; the
status line then shows `sampled 1:n`. With ClickHouse the bytes are never
sampled that way, but a window is cut to its 200 000 largest conversations:
in long windows of a busy network the smallest ones are missing.

## Built on

| Project | Role | Licence |
| --- | --- | --- |
| [Akvorado](https://github.com/akvorado/akvorado) | optional: collects the flows; its table layout is the one Akvarelo reads | AGPL-3.0 |
| [ClickHouse](https://github.com/ClickHouse/ClickHouse) | the database the flows live in | Apache-2.0 |
| [Cytoscape.js](https://github.com/cytoscape/cytoscape.js) | graph rendering and interaction | MIT |
| [cytoscape-fcose](https://github.com/iVis-at-Bilkent/cytoscape.js-fcose) | compound-aware force layout | MIT |
| [cose-base](https://github.com/iVis-at-Bilkent/cose-base), [layout-base](https://github.com/iVis-at-Bilkent/layout-base) | layout primitives behind fcose | MIT |
| [Mermaid](https://github.com/mermaid-js/mermaid) | preview of the Mermaid export | MIT, bundled parts listed in the file |
| [gopkg.in/yaml.v3](https://github.com/go-yaml/yaml) | configuration parsing | MIT and Apache-2.0 |
| [modernc.org/sqlite](https://gitlab.com/cznic/sqlite) | SQLite without cgo, for diagrams and templates | BSD-3-Clause |
| [distroless](https://github.com/GoogleContainerTools/distroless) | container base image | Apache-2.0 |
| Go standard library | HTTP server, templating, embedding | BSD-3-Clause |

Akvarelo neither links against Akvorado nor derives from it — it reads
ClickHouse tables in the same layout, which does not place this project under the
AGPL. Upstream licence texts sit next to the files they cover:
`web/vendor/*.LICENSE`; Go module licences ship with the modules.

## Licence

MIT — see [LICENSE](LICENSE).
