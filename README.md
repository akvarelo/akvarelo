<img src="assets/logo.svg" width="72" align="right" alt="">

# Akvarelo

See which devices on your network actually talk to each other: an interactive
dependency graph over Akvorado's NetFlow data in ClickHouse. Single Go binary.

> An evening vibe-coding project. I could not find a tool that does this, so I
> built one. It sits on top of [Akvorado](https://github.com/akvorado/akvorado),
> which collects and enriches the flows, and reads them straight out of
> ClickHouse. **Every line of code in this repository was written by Claude
> Code (Opus 5).** The result is a single Go binary — UI, API and all assets
> included, nothing else to deploy.

**Status: milestone 1.** The front end and the API work end to end, but the
flows come from a built-in generator. The ClickHouse backend is next.

## How it fits together

```mermaid
flowchart LR
  R["Routers, switches"] -->|NetFlow / sFlow| A[Akvorado]
  A -->|writes flows| C[(ClickHouse)]
  K[Akvarelo] -->|read-only SQL| C
  B[Browser] -->|HTTP| K
  K -.->|milestone 1| D[Demo generator]

  style K stroke-width:2px
```

Akvorado owns collection, enrichment and storage. Akvarelo only reads: it
aggregates the flows into a graph and serves the UI that draws it.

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
| `-log-level` | `info` | `debug`, `info`, `warn`, `error` |

## Roadmap

1. **Working front and back end** — graph, filters, flow table, CSV. *Done on
   demo data; the ClickHouse store is the remaining piece.*
2. **Minimal container build** — distroless image, no runtime dependencies.
3. **Flatcar template** — appliance deployment with Akvorado and Akvarelo
   side by side, configured on first boot.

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
    ext["8.8.8.8"]
  end

  sd --- dc01(("dc01"))
  sd --- dc02(("dc02"))
```

* **Groups** are Akvorado network names. Without one, the /24 is used instead
  and the group is drawn dashed. Click a group to expand it into its devices.
* **A subnet with a single active device** is drawn as that device. A group
  with one member is not a group.
* **Rings** put private address space inside and everything else on an
  `Internet` ring outside.
* **Bubbles** group networks inside the internal ring by Akvorado's `site` and
  `role` attributes — optionally nested, roles inside sites. Bubbles that
  would hold one network are dropped again.
* **Edges** are directed and summed over all ports. Width is logarithmic in
  bytes, the label names the largest service, and labels appear once per
  bundle rather than once per edge.
* **Roles** are a heuristic: a device that was reached on a fixed port by at
  least `role_min_peers` distinct addresses counts as a server.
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
tcp.dstport == 445 && ip.src == 10.20.0.0/16        Wireshark
Port = 445 AND SrcAddr IN 10.20.0.0/16              Akvorado / SQL
```

| | |
| --- | --- |
| Fields | `SrcAddr` `DstAddr` `SrcName` `DstName` `SrcGroup` `DstGroup` `SrcSite` `DstSite` `SrcRole` `DstRole` `SrcScope` `DstScope` `Port` `Proto` `Service` `Bytes` |
| Either end | `Addr` `Name` `Group` `Site` `Role` `Scope` — match source *or* destination |
| Equality | `=` `==` `eq` · `!=` `ne` |
| Ordering | `<` `>` `<=` `>=` · `lt` `gt` `le` `ge` — numbers only |
| Membership | `IN (a, b)` · `in {a, b}` · `NOT IN` |
| Substring | `contains "dc"` · `LIKE "dc%"` |
| Logic | `AND` `&&` · `OR` `\|\|` · `NOT` `!` · parentheses |
| Addresses | take a prefix: `ip.src == 10.20.0.0/16` |

Names and values are case-insensitive. Aliases cover Akvorado's column names
(`DstPort`, `SrcNetName`, `SrcNetSite`, `SrcNetRole`) and Wireshark's
(`ip.src`, `ip.addr`, `tcp.dstport`, `udp.port`, `frame.len`). Fields that
flow records do not carry — `tcp.srcport`, `eth.addr`, `tcp.flags` — say so
explicitly.

Two deliberate differences from Wireshark:

* `tcp.dstport == 53` carries its protocol and will not match DNS over UDP.
  Plain `Port = 53` matches both.
* `ip.addr != 10.0.0.1` means **neither end** is that address, rather than
  Wireshark's "some address field differs", which is true for nearly every
  packet.

Only whitelisted field names are accepted and every value becomes a bound
parameter, so this is not an SQL passthrough. The grammar is Akvarelo's own:
Akvorado is AGPL-3.0, and importing its parser would place this project under
the AGPL too.

## Configuration

`config.example.yaml` lists every value; all of them are optional. The
`services` section extends the built-in port table rather than replacing it.

```yaml
listen: ":8080"
clickhouse:
  addr: "clickhouse:9000"
  database: "default"
  username: "akvarelo"
graph:
  default_window: 1h
  max_window: 168h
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
| `GET /api/services` | port-to-service table |
| `GET /api/filter/fields` | fields the advanced filter accepts |
| `GET /api/health` | status, mode, version |

Common parameters: `window` (`15m` … `168h`) or explicit `from`/`to`, `q`,
`dir` (`any`/`src`/`dst`), `port`, `filter`, `expanded`, `rings`, `cluster`.
The flow table adds `by` (`device`/`group`/`view`), `limit` and, for CSV,
`cols`.

```bash
curl 'localhost:8080/api/graph?window=1h&expanded=Server-DC&port=SMB' | jq .meta
```

The UI mirrors its state into the URL, so a view can be shared:
`http://localhost:8080/?q=nvr01&dir=src&expanded=IoT&cluster=site`

## Development

```bash
nix develop
go test ./...
golangci-lint run ./...
nix build                # static binary in ./result/bin/akvarelo
```

```
cmd/akvarelo/       main, flags, shutdown
internal/config/    YAML configuration and the service table
internal/filter/    advanced filter: lexer, parser, evaluator, SQL
internal/flow/      core types, Store interface, graph builder, flow table
internal/demo/      topology and flow generator (milestone 1)
internal/httpapi/   routes, query parsing, JSON and CSV
web/                frontend, embedded into the binary
```

`flow.Store` is the seam to the data. Milestone 2 adds a second
implementation against ClickHouse; builder, API and UI stay as they are. Each
method is one query:

| Method | ClickHouse equivalent |
| --- | --- |
| `Aggregate` | `GROUP BY src, dst, port` over the window |
| `Groups` | `uniq(Addr) GROUP BY NetName` |
| `Devices` | `DISTINCT Addr WHERE NetName = ?` |
| `ServicePeers` | `uniq(SrcAddr) GROUP BY DstAddr, DstPort` |
| `GroupsWithDevice` | `DISTINCT NetName` matching the search term |

Frontend libraries live in `web/vendor/`, Go dependencies in `vendor/`. Both
are committed, so the build needs no network and the binary pulls nothing from
a CDN at runtime.

In demo mode, windows beyond twelve hours are sampled and scaled up; the
status line then shows `sampled 1:n`. ClickHouse will aggregate in full.

## Built on

| Project | Role | Licence |
| --- | --- | --- |
| [Akvorado](https://github.com/akvorado/akvorado) | collects, enriches and stores the flows | AGPL-3.0 |
| [ClickHouse](https://github.com/ClickHouse/ClickHouse) | the database the flows live in | Apache-2.0 |
| [Cytoscape.js](https://github.com/cytoscape/cytoscape.js) | graph rendering and interaction | MIT |
| [cytoscape-fcose](https://github.com/iVis-at-Bilkent/cytoscape.js-fcose) | compound-aware force layout | MIT |
| [cose-base](https://github.com/iVis-at-Bilkent/cose-base), [layout-base](https://github.com/iVis-at-Bilkent/layout-base) | layout primitives behind fcose | MIT |
| [gopkg.in/yaml.v3](https://github.com/go-yaml/yaml) | configuration parsing | MIT and Apache-2.0 |
| [distroless](https://github.com/GoogleContainerTools/distroless) | container base image | Apache-2.0 |
| Go standard library | HTTP server, templating, embedding | BSD-3-Clause |

Akvarelo neither links against Akvorado nor derives from it — it reads the
ClickHouse tables Akvorado fills, which does not place this project under the
AGPL. Upstream licence texts sit next to the files they cover:
`vendor/gopkg.in/yaml.v3/LICENSE` and `web/vendor/*.LICENSE`.

## Licence

MIT — see [LICENSE](LICENSE).
