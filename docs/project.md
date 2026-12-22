# Project

## Goal

See which devices talk to each other and document it as diagrams, from
NetFlow data in ClickHouse. Easy to set up, easy to use, no
feature for the last corner case.

## Scope

In:

- Flow graph over the flows in ClickHouse (Akvorado's table layout).
- Diagrams built from the flows, exportable and importable.
- Search and export of flows.
- Device names from reverse DNS, editable, with extra addresses per device.
- Network list in the web UI: name, role, site and the gateway it ends on
  (core or a firewall). Private networks seen in the flows but missing in
  the list are shown for adding.
- Path colouring from the gateways: local / core / firewall / internet.
- Filter templates (for example "hide ephemeral ports", "hide multicast").

Out (for now):

- Firewall rules and syslog: that is [Akvokluzo](https://github.com/akvarelo/akvokluzo).
- Deployment, login, certificates: that is the
  [appliance](https://github.com/akvarelo/appliance).
- IPAM / inventory import (NetBox and the like).
- Port range aggregation in the graph. Filter templates replace it.

## Milestones

### M1 – Clean core (done)

- ClickHouse store: one aggregated query per window, cache.
- State in SQLite: diagrams, custom objects, filter templates.
- Diagram export/import as one JSON file per diagram.
- Demo mode for development.

### M2 – Device and network metadata (done)

- Device list: name, source (PTR / manual), when it was resolved, extra
  addresses. Manual names override PTR.
- Network list, edited in the UI, applied at query time.
- Undocumented networks per /24 with device count and last seen.

### M3 – Paths

- Path colouring from the gateway in the network list: graph edges show
  local / core / firewall (which one) / internet.

## Open questions

None at the moment.
