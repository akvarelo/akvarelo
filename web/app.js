/* Akvarelo UI.
   The graph draws a collapsed group as a single node and an expanded one as a
   Cytoscape compound. The client decides which groups are open; the server
   resolves the edges, so the byte sums stay correct for any mix of open and
   collapsed groups. */

(function () {
  'use strict';

  const REFRESH_MS = 60000;
  // This many of the largest edges keep a permanent service label.
  const LABELLED_EDGES = 30;
  const MAX_FIT_ZOOM = 1.6;
  const STORE_KEY = 'akvarelo:';

  const state = {
    expanded: new Set(),
    // Site/role bubbles whose state differs from the default (outermost
    // collapsed, inner open; all open with a search or filter).
    toggled: new Set(),
    expandable: [],
    rings: [],
    ringGeometry: null,
    children: new Set(), // nodes inside a hull at the last layout
    auto: true,
    ringMode: load('ringMode', 'scope'),
    labelMode: load('labelMode', 'smart'),
    clusterMode: load('clusterMode', 'site'),
    tableOpen: load('tableOpen', false),
    tableHeight: load('tableHeight', 300),
    columns: load('columns', null),
    sort: { key: 'bytes', desc: true },
    rows: [],
    lastTableQuery: null,
    tableQuery: null, // the last one asked for
    scope: null, // see currentScope
    scopeNode: null,
    nextRefresh: 0,
    requestSeq: 0,
    lastSignature: '',
    firstLayout: true,
    inFlight: false,
  };

  function load(key, fallback) {
    try {
      const raw = localStorage.getItem(STORE_KEY + key);
      return raw === null ? fallback : JSON.parse(raw);
    } catch {
      return fallback;
    }
  }

  function save(key, value) {
    try {
      localStorage.setItem(STORE_KEY + key, JSON.stringify(value));
    } catch {
      /* private mode or full quota - not worth bothering the user */
    }
  }

  const el = {};
  let tpl = null; // filter templates, set up once the elements are known
  for (const [name, id] of Object.entries({
    cy: 'cy', rings: 'rings', form: 'filters', search: 'f-search', dir: 'f-dir',
    port: 'f-port', window: 'f-window', ringMode: 'f-rings', clusterMode: 'f-cluster',
    labelMode: 'f-labels', filter: 'f-filter', filterError: 'filter-error',
    filterHelp: 'filter-help', filterHelpToggle: 'filter-help-toggle',
    filterFields: 'filter-fields', advanced: 'advanced',
    auto: 'f-auto',
    countdown: 'countdown', services: 'service-list', details: 'details',
    status: 'status', toast: 'toast', spinner: 'spinner', mode: 'mode-line',
    reset: 'btn-reset', collapseAll: 'btn-collapse-all', expandAll: 'btn-expand-all',
    fit: 'btn-fit', relayout: 'btn-relayout',
    chips: 'expanded-chips', ctx: 'ctx-menu', tablePanel: 'table-panel',
    tableBtn: 'btn-table', tableCount: 'table-count', flowsHead: 'flows-head',
    tableScope: 'table-scope',
    tableResize: 'table-resize',
    flowsBody: 'flows-body', tableMode: 't-mode', groupBy: 't-groupby',
    colsBtn: 'btn-cols', colMenu: 'col-menu', csv: 'btn-csv',
  })) {
    el[name] = document.getElementById(id);
  }
  if (window.FilterBuilder) {
    tpl = window.FilterBuilder.templates(document.getElementById('f-templates'), {
      textarea: el.filter,
      onChange: () => reload({ relayout: true }),
    });
  }

  /* ---------- Formatting ---------- */

  const { esc: escapeHTML, bytes: formatBytes, num: formatCount, api } = Kit;

  /* ---------- Theme ---------- */

  // Cytoscape does not follow CSS variables: restyle when the theme changes.
  document.addEventListener('kit:theme', () => {
    if (!window.cyInstance) return;
    cyInstance.style(buildStyle());
    drawRings();
  });

  function cssVar(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  /* ---------- Cytoscape ---------- */

  cytoscape.use(cytoscapeFcose);

  // Edge width is logarithmic; otherwise one backup job dwarfs everything.
  const scale = { logMin: 0, logMax: 1 };

  function edgeWidth(ele) {
    const b = Math.log10(Number(ele.data('bytes')) + 1);
    const span = scale.logMax - scale.logMin;
    const t = span > 0 ? (b - scale.logMin) / span : 0.5;
    return 1.6 + 8 * Math.min(1, Math.max(0, t));
  }

  function volumeSize(ele, base, span) {
    const total = Number(ele.data('bytesIn')) + Number(ele.data('bytesOut'));
    const t = Math.log10(total + 1) / 12;
    return base + span * Math.min(1, Math.max(0, t));
  }

  function groupWidth(ele) {
    const label = String(ele.data('display') || '');
    return Math.max(volumeSize(ele, 70, 60), label.length * 7.2 + 26);
  }

  function groupHeight(ele) {
    return volumeSize(ele, 34, 18);
  }

  function deviceSize(ele) {
    return volumeSize(ele, 22, 40);
  }

  function buildStyle() {
    const fg = cssVar('--fg');
    const bg = cssVar('--bg');
    const accent = cssVar('--accent');
    const edge = cssVar('--edge');
    const edgeStrong = cssVar('--edge-strong');

    return [
      {
        selector: 'node',
        style: {
          'label': 'data(display)',
          // No text outline: a halo around the glyphs is what makes labels
          // hard to read. Solid colour on a solid background instead.
          'color': fg,
          'font-size': 11,
          'text-valign': 'center',
          'text-halign': 'center',
          'text-wrap': 'none',
        },
      },
      {
        selector: 'node[kind = "group"]',
        style: {
          'shape': 'round-rectangle',
          'width': groupWidth,
          'height': groupHeight,
          'background-color': cssVar('--group-fill'),
          'border-width': 2,
          'border-color': accent,
          'font-size': 12,
          'font-weight': 600,
        },
      },
      {
        selector: 'node[kind = "group"][?auto]',
        style: { 'border-color': cssVar('--auto'), 'border-style': 'dashed' },
      },
      {
        selector: 'node[kind = "group"][scope = "external"]',
        style: { 'border-color': cssVar('--external') },
      },
      {
        // A bubble per site or role. No fill, so the edges crossing it stay
        // readable; the dashed rim and the label do the grouping.
        selector: 'node[kind = "cluster"]',
        style: {
          'shape': 'round-rectangle',
          'corner-radius': 60,
          'background-opacity': 0.14,
          'background-color': cssVar('--accent'),
          'border-width': 1.5,
          'border-style': 'dashed',
          'border-color': cssVar('--border-strong'),
          'padding': 46,
          'text-valign': 'top',
          'text-halign': 'center',
          'text-margin-y': -12,
          'font-size': 17,
          'font-weight': 700,
          'color': cssVar('--fg-muted'),
          'text-transform': 'uppercase',
          // Bubble names must survive zooming out - they are the orientation.
          'min-zoomed-font-size': 0,
        },
      },
      {
        selector: 'node[kind = "cluster"][clusterKind = "role"]',
        style: { 'border-color': cssVar('--server'), 'background-color': cssVar('--server'), 'font-size': 14 },
      },
      {
        // A collapsed bubble is one node, a little larger than a group.
        selector: 'node[kind = "cluster"][?collapsed]',
        style: {
          'width': (n) => groupWidth(n) * 1.25,
          'height': (n) => groupHeight(n) * 1.25,
          'corner-radius': 18,
          'padding': 0,
          'background-opacity': 0.35,
          'border-width': 2,
          'border-style': 'solid',
          'text-valign': 'center',
          'text-margin-y': 0,
          'text-transform': 'none',
          'font-size': 14,
          'color': cssVar('--fg'),
        },
      },
      {
        selector: 'node[kind = "group"][?expanded]',
        style: {
          'background-color': cssVar('--group-fill-open'),
          // Fully opaque: an expanded group is busy enough without the edges
          // that merely pass behind it showing through.
          'background-opacity': 1,
          'border-width': 1.5,
          'border-color': cssVar('--border-strong'),
          'text-valign': 'top',
          'text-halign': 'center',
          'text-margin-y': -8,
          'padding': 34,
        },
      },
      {
        selector: 'node[kind = "device"]',
        style: {
          'shape': 'ellipse',
          'width': deviceSize,
          'height': deviceSize,
          'background-color': cssVar('--client'),
          'border-width': 1,
          'border-color': bg,
          'text-valign': 'bottom',
          'text-margin-y': 3,
          'font-size': 10,
          // Device labels sit on the canvas, so they get a solid plate
          // instead of an outline.
          'text-background-color': bg,
          'text-background-opacity': 1,
          'text-background-shape': 'roundrectangle',
          'text-background-padding': 2,
        },
      },
      {
        selector: 'node[kind = "device"][role = "server"]',
        style: { 'background-color': cssVar('--server'), 'shape': 'round-diamond', 'font-weight': 600 },
      },
      {
        selector: 'node[kind = "device"][scope = "external"]',
        style: { 'background-color': cssVar('--external') },
      },
      {
        // A subnet represented by a single device: no hull, but a rim as a
        // hint that a whole network stands behind it.
        selector: 'node[?solo]',
        style: { 'border-width': 2, 'border-color': cssVar('--border-strong'), 'font-weight': 600 },
      },
      {
        selector: 'edge',
        style: {
          'curve-style': 'bezier',
          'width': edgeWidth,
          'line-color': edge,
          'target-arrow-color': edge,
          'target-arrow-shape': 'triangle',
          'arrow-scale': 0.85,
          'font-size': 10,
          'font-weight': 600,
          'color': fg,
          'text-rotation': 'autorotate',
          'text-background-color': bg,
          'text-background-opacity': 1,
          'text-background-shape': 'roundrectangle',
          'text-background-padding': 3,
          // Lift the label off the line instead of striking it through.
          'text-margin-y': -9,
          'min-zoomed-font-size': 6,
          'opacity': 0.9,
        },
      },
      // The way the traffic takes, when Akvarelo knows where networks
      // terminate (gateway in the network list).
      { selector: 'edge[path = "routed"]', style: { 'line-color': cssVar('--path-routed'), 'target-arrow-color': cssVar('--path-routed'), 'line-style': 'dashed' } },
      { selector: 'edge[path = "firewall"]', style: { 'line-color': cssVar('--path-firewall'), 'target-arrow-color': cssVar('--path-firewall') } },
      { selector: 'edge[path = "internet"]', style: { 'line-color': cssVar('--path-internet'), 'target-arrow-color': cssVar('--path-internet') } },
      { selector: 'edge[path = "local"]', style: { 'line-style': 'dotted', 'opacity': 0.6 } },
      { selector: 'edge[?showLabel]', style: { 'label': 'data(label)' } },
      // Hovering an edge or selecting it shows its service. Hovering a node
      // only highlights: labelling every incident edge makes the text flicker
      // as the mouse crosses a hub.
      { selector: 'edge.labelled, edge:selected', style: { 'label': 'data(label)' } },
      {
        selector: 'edge.highlight, edge:selected',
        style: {
          'line-color': edgeStrong,
          'target-arrow-color': edgeStrong,
          'opacity': 1,
          'z-index': 10,
        },
      },
      // Cytoscape draws a grey halo under the cursor while the background is
      // pressed. It adds nothing here.
      { selector: 'core', style: { 'active-bg-opacity': 0, 'active-bg-size': 0 } },
      { selector: 'node:selected', style: { 'border-width': 3, 'border-color': cssVar('--warn') } },
      {
        selector: 'edge:selected',
        style: { 'line-color': cssVar('--warn'), 'target-arrow-color': cssVar('--warn') },
      },
      // Everything but the picked connection, see spotlight().
      { selector: 'node.faded', style: { 'opacity': 0.15 } },
      { selector: 'edge.faded', style: { 'opacity': 0.05 } },
    ];
  }

  // Cytoscape caches rendered elements at quantised zoom levels and scales
  // the bitmap in between, which softens labels below zoom 1. A higher ratio
  // gives that downscale a sharper source; past 3 it only costs memory.
  const TEXTURE_RATIO = Math.min(3, (window.devicePixelRatio || 1) * 2);

  const cy = cytoscape({
    container: el.cy,
    minZoom: 0.05,
    maxZoom: 4,
    pixelRatio: TEXTURE_RATIO,
    style: buildStyle(),
  });
  window.cyInstance = cy;

  const layoutOptions = (randomize) => ({
    name: 'fcose',
    // 'proof' costs several hundred milliseconds per expand for no visible
    // gain here.
    quality: 'default',
    randomize,
    animate: false,
    fit: true,
    padding: 45,
    nodeDimensionsIncludeLabels: true,
    uniformNodeDimensions: false,
    packComponents: true,
    nodeRepulsion: 22000,
    idealEdgeLength: (edge) =>
      edge.source().isChild() && edge.target().isChild() ? 130 : 220,
    edgeElasticity: 0.25,
    gravity: 0.25,
    gravityCompound: 1.5,
    gravityRangeCompound: 1.2,
    nestingFactor: 0.1,
    numIter: 1500,
  });

  function capZoom() {
    if (cy.zoom() <= MAX_FIT_ZOOM) return;
    cy.zoom({ level: MAX_FIT_ZOOM, renderedPosition: { x: cy.width() / 2, y: cy.height() / 2 } });
    cy.center();
  }

  /* ---------- Rings ---------- */

  // Move a node. For a compound the children have to move, because the
  // parent's position is derived from them.
  function moveNode(node, x, y) {
    if (!node.isParent()) {
      node.position({ x, y });
      return;
    }
    const p = node.position();
    const dx = x - p.x;
    const dy = y - p.y;
    node.descendants().forEach((child) => {
      if (child.isParent()) return;
      const cp = child.position();
      child.position({ x: cp.x + dx, y: cp.y + dy });
    });
  }

  // The outer rings are not part of the force layout: hundreds of providers
  // would push the networks around, and they get their place afterwards.
  function innerElements() {
    const inner = state.rings.length ? cy.nodes().filter((n) => !n.isChild() && n.data('ring') === state.rings[0].name) : cy.collection();
    if (inner.empty()) return cy.elements();
    const nodes = inner.union(inner.descendants());
    return nodes.union(nodes.edgesWith(nodes));
  }

  // The direction in which the peers of an outer node lie.
  function peerAngle(node, cx, cy0) {
    let x = 0, y = 0;
    node.union(node.descendants()).connectedEdges().connectedNodes().forEach((p) => {
      if (p.same(node) || p.ancestors().contains(node)) return;
      const at = p.position();
      x += at.x - cx;
      y += at.y - cy0;
    });
    return Math.atan2(y, x);
  }

  // rowAngles walks around a circle and gives every box the angle it needs to
  // clear the one before it: beside each other where the circle runs level,
  // above each other at its sides. total is the whole way round.
  function rowAngles(boxes, r, extra) {
    const angles = [];
    let a = -Math.PI;
    boxes.forEach((b, i) => {
      angles.push(a);
      const next = boxes[(i + 1) % boxes.length];
      const w = (b.w + next.w) / 2 + ROW_GAP;
      const h = (b.h + next.h) / 2 + ROW_GAP;
      // the middle of the step decides whether it runs level
      const step = (at) => Math.min(w / Math.abs(Math.sin(at)), h / Math.abs(Math.cos(at)), 2 * w) / r;
      a += step(a + step(a) / 2) + extra;
    });
    return { angles, total: a + Math.PI };
  }

  const ROW_GAP = 24;

  // placeRows puts nodes on circles from radius on outwards, the largest by
  // traffic inside, and returns the circles' outer edge. Within a circle the
  // order follows the peers.
  function placeRows(set, radius, cx, cy0) {
    const todo = set.toArray()
      .sort((a, b) => b.isParent() - a.isParent() ||
        b.data('bytesIn') + b.data('bytesOut') - a.data('bytesIn') - a.data('bytesOut'))
      .map((node) => {
        const box = node.boundingBox({ includeEdges: false });
        return { node, w: box.w, h: box.h, angle: peerAngle(node, cx, cy0) };
      });
    let rows = 0;
    let mid = radius;
    while (todo.length) {
      const half = todo[0].node.isParent() ? Math.max(...todo.filter((b) => b.node.isParent()).map((b) => Math.hypot(b.w, b.h) / 2))
        : Math.max(...todo.map((b) => b.w)) / 2;
      mid = radius + half;
      const order = (n) => todo.slice(0, n).sort((a, b) => a.angle - b.angle);
      let lo = 1, hi = todo.length;
      while (lo < hi) {
        const n = Math.ceil((lo + hi) / 2);
        if (rowAngles(order(n), mid, 0).total <= 2 * Math.PI) lo = n;
        else hi = n - 1;
      }
      const row = order(lo);
      let angles = row.map((b) => b.angle);
      if (row.length >= 4) {
        // spread the rest of the circle evenly
        let min = 0, max = 2 * Math.PI / row.length;
        for (let i = 0; i < 20; i++) {
          const extra = (min + max) / 2;
          if (rowAngles(row, mid, extra).total <= 2 * Math.PI) min = extra;
          else max = extra;
        }
        angles = rowAngles(row, mid, min).angles;
      } else {
        // A few stay in the direction of their peers, clear of each other.
        const need = rowAngles(row, mid, 0).total / row.length;
        for (let i = 1; i < angles.length; i++) angles[i] = Math.max(angles[i], angles[i - 1] + need);
      }
      row.forEach((b, i) => moveNode(b.node, cx + mid * Math.cos(angles[i]), cy0 + mid * Math.sin(angles[i])));
      todo.splice(0, lo);
      radius = mid + half + ROW_GAP;
      rows++;
    }
    return { rows, mid, edge: radius };
  }

  function topPlaces() {
    const places = new Map();
    cy.nodes().forEach((n) => {
      if (n.isChild()) return;
      places.set(n.id(), { ring: n.data('ring'), x: n.position('x'), y: n.position('y'), w: n.boundingBox({ includeEdges: false }).w, hull: n.isParent() });
    });
    return places;
  }

  // refreshOuter handles the common refresh: a few providers came or went.
  // Everything else keeps its place; newcomers take the free places, the rest
  // of them a new circle outside. False when more than that changed.
  function refreshOuter(before) {
    const g = state.ringGeometry;
    if (!g || g.rings.length !== 2) return false;
    const outer = g.rings[1];
    const now = topPlaces();
    const free = [];
    for (const [id, p] of before) {
      const n = now.get(id);
      if (n && n.ring === p.ring && n.hull === p.hull) continue;
      if (n || p.hull || p.ring !== outer.name) return false;
      free.push(p);
    }
    let added = cy.collection();
    for (const [id, p] of now) {
      if (before.has(id)) continue;
      if (p.hull || p.ring !== outer.name) return false;
      added = added.union(cy.getElementById(id));
    }
    if (cy.nodes().some((n) => n.isChild() && !state.children.has(n.id()))) return false;
    const rest = added.filter((n) => {
      const w = n.boundingBox({ includeEdges: false }).w;
      const i = free.findIndex((p) => p.w + ROW_GAP / 2 >= w);
      if (i < 0) return true;
      n.position({ x: free[i].x, y: free[i].y });
      free.splice(i, 1);
      return false;
    });
    if (rest.nonempty()) {
      g.edge = placeRows(rest, g.edge, g.cx, g.cy).edge;
      outer.r = g.edge;
    }
    return true;
  }

  // fcose places compounds by nesting forces but does not guarantee that
  // sibling boxes stay apart, and more iterations do not fix it. Overlapping
  // boxes are pushed apart afterwards along the axis of least penetration.
  // Only pairs with at least one compound; separating plain devices would
  // fight the layout.
  const SEPARATION_PASSES = 14;
  const SEPARATION_PAD = 26;

  // Only sibling groups containing a compound are worth scanning; a parent
  // of 45 devices would otherwise cost a thousand pair checks per pass.
  function compoundSiblings() {
    const groups = new Map();
    cy.nodes().forEach((n) => {
      const key = n.isChild() ? n.parent().id() : '';
      if (!groups.has(key)) groups.set(key, { any: false, nodes: [] });
      const g = groups.get(key);
      g.nodes.push(n);
      if (n.isParent()) g.any = true;
    });
    const out = [];
    for (const g of groups.values()) {
      if (g.any && g.nodes.length > 1) out.push(g.nodes);
    }
    return out;
  }

  function separateCompounds() {
    const groups = compoundSiblings();
    for (let pass = 0; pass < SEPARATION_PASSES; pass++) {
      let moved = false;
      for (const siblings of groups) {
        for (let i = 0; i < siblings.length; i++) {
          for (let j = i + 1; j < siblings.length; j++) {
            const a = siblings[i];
            const b = siblings[j];
            if (!a.isParent() && !b.isParent()) continue;
            if (pushApart(a, b)) moved = true;
          }
        }
      }
      if (!moved) return;
    }
  }

  function pushApart(a, b) {
    const A = a.boundingBox();
    const B = b.boundingBox();
    const dx = Math.min(A.x2, B.x2) - Math.max(A.x1, B.x1);
    const dy = Math.min(A.y2, B.y2) - Math.max(A.y1, B.y1);
    if (dx <= 0 || dy <= 0) return false;

    const pa = a.position();
    const pb = b.position();
    if (dx < dy) {
      const shift = (dx + SEPARATION_PAD) / 2;
      const dir = (A.x1 + A.x2) <= (B.x1 + B.x2) ? -1 : 1;
      moveNode(a, pa.x + dir * shift, pa.y);
      moveNode(b, pb.x - dir * shift, pb.y);
    } else {
      const shift = (dy + SEPARATION_PAD) / 2;
      const dir = (A.y1 + A.y2) <= (B.y1 + B.y2) ? -1 : 1;
      moveNode(a, pa.x, pa.y + dir * shift);
      moveNode(b, pb.x, pb.y - dir * shift);
    }
    return true;
  }

  // Arrange the rings from the inside out. The innermost ring keeps whatever
  // the layout produced - forcing it onto a circle as well would throw away
  // the structure the layout found. Every outer ring lands on one or more
  // circles around it, see placeRows.
  function arrangeRings() {
    state.ringGeometry = null;
    if (!state.rings.length) {
      drawRings();
      return;
    }

    const tops = cy.nodes().filter((n) => !n.isChild());
    const byRing = state.rings.map((r) => tops.filter((n) => n.data('ring') === r.name));
    if (byRing.every((set) => set.length === 0)) {
      drawRings();
      return;
    }

    const inner = byRing[0].length ? byRing[0] : tops;
    state.children = new Set(cy.nodes().filter((n) => n.isChild()).map((n) => n.id()));
    const bb = inner.boundingBox();
    const cx = (bb.x1 + bb.x2) / 2;
    const cy0 = (bb.y1 + bb.y2) / 2;

    // The circle has to hold every corner of every node, label included: a
    // tall group box sticks out of a circle sized by its half-height, and its
    // title would sit right on the ring's own label.
    let radius = 0;
    inner.forEach((n) => {
      const b = n.boundingBox();
      for (const x of [b.x1, b.x2]) {
        for (const y of [b.y1, b.y2]) radius = Math.max(radius, Math.hypot(x - cx, y - cy0));
      }
    });
    radius += 30;

    const geometry = [{ name: state.rings[0].name, r: radius, internet: !state.rings[0].internal }];

    for (let i = 1; i < byRing.length; i++) {
      const set = byRing[i];
      if (set.length === 0) continue;

      const placed = placeRows(set, radius + 90, cx, cy0);
      // One circle of nodes sits on its ring, several are enclosed by it.
      geometry.push({ name: state.rings[i].name, r: placed.rows > 1 ? placed.edge : placed.mid, internet: !state.rings[i].internal });
      radius = placed.edge;
    }

    state.ringGeometry = { cx, cy: cy0, rings: geometry, edge: radius };
    cy.fit(undefined, 50);
    capZoom();
    drawRings();
  }

  // Draw the rings as an SVG below the graph and label each circle.
  function drawRings() {
    const g = state.ringGeometry;
    if (!g) {
      el.rings.innerHTML = '';
      return;
    }
    const z = cy.zoom();
    const pan = cy.pan();
    const cx = g.cx * z + pan.x;
    const cy0 = g.cy * z + pan.y;

    el.rings.innerHTML = g.rings.map((ring) => {
      const r = ring.r * z;
      const cls = ring.internet ? ' class="internet"' : '';
      return `<circle${cls} cx="${cx.toFixed(1)}" cy="${cy0.toFixed(1)}" r="${r.toFixed(1)}"></circle>` +
        `<text x="${cx.toFixed(1)}" y="${(cy0 - r - 8).toFixed(1)}">${escapeHTML(ring.name)}</text>`;
    }).join('');
  }

  cy.on('viewport', drawRings);
  window.addEventListener('resize', () => {
    cy.resize();
    drawRings();
  });

  /* ---------- Parameters and loading ---------- */

  // currentParams builds the API query. For the address bar (url) the
  // templates stay a list of ids instead of being merged into the filter.
  function currentParams(url = false) {
    const p = new URLSearchParams();
    const q = el.search.value.trim();
    if (q) p.set('q', q);
    if (el.dir.value !== 'any') p.set('dir', el.dir.value);
    const port = el.port.value.trim();
    if (port) p.set('port', port);
    const own = el.filter.value.trim();
    if (url) {
      if (own) p.set('filter', own);
      if (tpl && tpl.ids().length) p.set('tpl', tpl.ids().join(','));
    } else {
      const expr = [tpl ? tpl.expr() : '', own ? `(${own})` : ''].filter(Boolean).join(' AND ');
      if (expr) p.set('filter', expr);
    }
    p.set('window', el.window.value);
    if (state.ringMode !== 'scope') p.set('rings', state.ringMode);
    if (state.clusterMode !== 'site') p.set('cluster', state.clusterMode);
    if (state.expanded.size) p.set('expanded', [...state.expanded].join(','));
    for (const id of state.toggled) p.append('bubble', id);
    return p;
  }

  function readURLState() {
    const p = new URLSearchParams(location.search);
    if (p.has('q')) el.search.value = p.get('q');
    if (p.has('port')) el.port.value = p.get('port');
    if (p.has('filter')) {
      el.filter.value = p.get('filter');
      el.advanced.open = true;
    }
    if (tpl && p.get('tpl')) tpl.set(p.get('tpl').split(','));
    for (const [input, key] of [[el.dir, 'dir'], [el.window, 'window']]) {
      const want = p.get(key);
      if (want && [...input.options].some((o) => o.value === want)) input.value = want;
    }
    const rings = p.get('rings');
    if (rings && [...el.ringMode.options].some((o) => o.value === rings)) state.ringMode = rings;
    el.ringMode.value = state.ringMode;
    const cluster = p.get('cluster');
    if (cluster && [...el.clusterMode.options].some((o) => o.value === cluster)) state.clusterMode = cluster;
    el.clusterMode.value = state.clusterMode;
    for (const name of (p.get('expanded') || '').split(',')) {
      if (name) state.expanded.add(name);
    }
    for (const id of p.getAll('bubble')) state.toggled.add(id);
  }

  function writeURLState() {
    const query = currentParams(true).toString();
    history.replaceState(null, '', query ? '?' + query : location.pathname);
  }

  async function reload(opts = {}) {
    const seq = ++state.requestSeq;
    state.inFlight = true;
    el.spinner.hidden = false;
    try {
      const params = currentParams();
      const tableQuery = tableParams().toString();
      const needTable = state.tableOpen && tableQuery !== state.lastTableQuery;
      const requests = [fetch('api/graph?' + params, { headers: { Accept: 'application/json' } })];
      if (needTable) requests.push(fetch('api/flows?' + tableQuery));

      const [graphRes, flowsRes] = await Promise.all(requests);
      const graph = await graphRes.json();
      if (seq !== state.requestSeq) return;
      if (!graphRes.ok) throw new Error(graph.error || graphRes.statusText);

      showFilterError(null);
      render(graph, opts);
      showStatus(graph);
      renderChips();
      writeURLState();

      if (flowsRes) {
        const table = await flowsRes.json();
        if (seq !== state.requestSeq) return;
        if (!flowsRes.ok) throw new Error(table.error || flowsRes.statusText);
        state.rows = table.rows || [];
        state.lastTableQuery = tableQuery;
        renderTable(table);
      }
    } catch (err) {
      if (seq !== state.requestSeq) return;
      if (err.message.startsWith('filter:')) {
        showFilterError(err.message.replace(/^filter:\s*/, ''));
      } else {
        el.status.textContent = 'Error: ' + err.message;
        el.status.classList.add('error');
        toast(err.message, 'error');
      }
    } finally {
      if (seq === state.requestSeq) {
        state.inFlight = false;
        el.spinner.hidden = true;
        state.nextRefresh = Date.now() + REFRESH_MS;
      }
    }
  }

  /* ---------- Rendering the graph ---------- */

  function nodeDisplay(n) {
    if (n.kind === 'cluster' && n.collapsed) {
      return '▸ ' + n.label + (n.devices ? '  ·  ' + n.devices : '');
    }
    if (n.kind === 'group') {
      if (n.expanded) return '▾ ' + n.label;
      return '▸ ' + n.label + (n.devices ? '  ·  ' + n.devices : '');
    }
    return n.label;
  }

  // data() merges, so a field left out keeps its previous value. Every field
  // is set explicitly.
  const NODE_DEFAULTS = {
    parent: null, expanded: false, collapsed: false, auto: false, solo: false, devices: 0,
    role: '', ports: [], addr: '', peers: 0, bytesIn: 0, bytesOut: 0,
    scope: 'internal', ring: '', site: '', netRole: '', clusterKind: '',
  };

  function toElements(graph) {
    const nodes = graph.nodes.map((n) => ({
      group: 'nodes',
      data: Object.assign({}, NODE_DEFAULTS, n, { display: nodeDisplay(n) }),
    }));

    // One label per bundle: a device is folded onto its group, so many
    // clients talking the same service to one server share a single label.
    const parentOf = new Map();
    for (const n of graph.nodes) parentOf.set(n.id, n.kind === 'device' ? n.parent : n.id);
    const bundleKey = (e) =>
      (parentOf.get(e.source) || e.source) + '>' + (parentOf.get(e.target) || e.target) + '|' + e.label;

    const seen = new Set();
    let labelled = 0;
    const edges = graph.edges.map((e) => {
      let show;
      if (state.labelMode === 'all') {
        show = true;
      } else if (state.labelMode === 'none') {
        show = false;
      } else {
        const key = bundleKey(e);
        show = labelled < LABELLED_EDGES && !seen.has(key);
        if (show) seen.add(key);
      }
      if (show) labelled++;
      return { group: 'edges', data: Object.assign({}, e, { showLabel: show }) };
    });
    return { nodes, edges };
  }

  // New nodes are seeded from the previous positions so expanding does not
  // scatter the graph: devices start where their group node stood, a
  // collapsed group at the centroid of the devices it replaces.
  function positionSnapshot() {
    const pos = new Map();
    const byGroup = new Map();
    cy.nodes().forEach((n) => {
      const p = n.position();
      pos.set(n.id(), { x: p.x, y: p.y });
      if (n.data('kind') === 'device') {
        const g = n.data('group');
        if (!byGroup.has(g)) byGroup.set(g, []);
        byGroup.get(g).push(p);
      }
    });
    return { pos, byGroup };
  }

  function seedPosition(data, snap) {
    if (data.kind === 'device') {
      const parent = snap.pos.get('grp:' + data.group);
      if (parent) {
        // Spread them a little, otherwise they all start on one point and the
        // layout has no gradient to work with.
        return { x: parent.x + (Math.random() - 0.5) * 90, y: parent.y + (Math.random() - 0.5) * 90 };
      }
      return null;
    }
    const members = snap.byGroup.get(data.group);
    if (!members || !members.length) return null;
    let x = 0, y = 0;
    for (const p of members) {
      x += p.x;
      y += p.y;
    }
    return { x: x / members.length, y: y / members.length };
  }

  function render(graph, opts) {
    const { nodes, edges } = toElements(graph);
    const snap = positionSnapshot();
    state.expandable = graph.meta.expandable || [];
    state.rings = graph.meta.rings || [];
    const hasPaths = (graph.edges || []).some((e) => e.path);
    document.querySelectorAll('.path-legend').forEach((li) => { li.hidden = !hasPaths; });

    const byteValues = graph.edges.map((e) => Math.log10(e.bytes + 1));
    scale.logMin = byteValues.length ? Math.min(...byteValues) : 0;
    scale.logMax = byteValues.length ? Math.max(...byteValues) : 1;

    const signature = nodes.map((n) => n.data.id).sort().join('|');
    const structureChanged = signature !== state.lastSignature;
    state.lastSignature = signature;

    const wanted = new Set([...nodes, ...edges].map((e) => e.data.id));

    const before = topPlaces();
    cy.batch(() => {
      cy.elements().forEach((ele) => {
        if (!wanted.has(ele.id())) cy.remove(ele);
      });
      // Groups first, then devices: a child needs its parent.
      for (const n of nodes) upsert(n, snap);
      for (const e of edges) upsert(e);
    });

    if (structureChanged && !opts.relayout && !state.firstLayout && refreshOuter(before)) {
      drawRings();
    } else if (structureChanged || opts.relayout) {
      const randomize = state.firstLayout || opts.randomize;
      state.firstLayout = false;
      const layout = innerElements().layout(layoutOptions(randomize));
      layout.one('layoutstop', () => {
        separateCompounds();
        arrangeRings();
        capZoom();
      });
      layout.run();
    } else {
      drawRings();
    }
    refreshDetails();
    syncScope();
  }

  function upsert(def, snap) {
    const existing = cy.getElementById(def.data.id);
    if (existing.nonempty()) {
      const want = def.data.parent || null;
      const have = existing.isChild() ? existing.parent().id() : null;
      existing.data(def.data);
      // data() does not re-parent; a node that gains or loses a parent has to
      // be moved explicitly.
      if (def.group === 'nodes' && want !== have) existing.move({ parent: want });
      return cy.getElementById(def.data.id);
    }
    if (snap && def.group === 'nodes') {
      const seed = seedPosition(def.data, snap);
      if (seed) return cy.add(Object.assign({}, def, { position: seed }));
    }
    return cy.add(def);
  }

  function renderChips() {
    const open = [...state.expanded].sort();
    el.chips.hidden = open.length === 0;
    el.chips.innerHTML = open.length === 0 ? '' :
      '<span class="chip-label">Expanded</span>' +
      open.map((g) => `<button type="button" class="chip" data-group="${escapeHTML(g)}">${escapeHTML(g)}</button>`).join('');
  }

  function showStatus(graph) {
    const m = graph.meta;
    el.status.classList.remove('error');
    let text = `${formatCount(m.nodes)} nodes · ${formatCount(m.edges)} edges · ` +
      `${formatBytes(m.totalBytes)} · ${m.queryMillis} ms`;
    if (m.sampled > 1) text += ` · sampled 1:${m.sampled}`;
    el.status.textContent = text;
    if (m.truncated) toast('View truncated – narrow the filter', 'warn');
    else hideToast();
  }

  function showFilterError(message) {
    el.filterError.hidden = !message;
    el.filterError.textContent = message || '';
    el.filter.classList.toggle('invalid', Boolean(message));
    if (message) el.advanced.open = true;
  }

  // Ctrl+Enter applies, like Akvorado's filter box. Plain Enter inserts a
  // newline, because a long expression wants to be readable.
  el.filter.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey)) {
      ev.preventDefault();
      reload({ relayout: true });
    }
  });

  el.filter.addEventListener('change', () => reload({ relayout: true }));

  el.filterHelpToggle.addEventListener('click', (ev) => {
    ev.preventDefault();
    el.filterHelp.hidden = !el.filterHelp.hidden;
  });

  let toastTimer = null;
  function toast(msg, kind) {
    el.toast.textContent = msg;
    el.toast.className = 'toast' + (kind ? ' ' + kind : '');
    el.toast.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(hideToast, 6000);
  }
  function hideToast() {
    el.toast.hidden = true;
  }

  /* ---------- Details and focus ---------- */

  function refreshDetails() {
    const sel = cy.$(':selected');
    // The tile over the graph shows only while something is selected.
    el.details.hidden = sel.length === 0;
    if (sel.length === 0) return;
    const ele = sel[0];
    el.details.innerHTML = ele.isNode() ? nodeDetails(ele.data()) : edgeDetails(ele.data());
  }

  function focusButton(label, filter, title) {
    return `<button type="button" data-focus='${escapeHTML(JSON.stringify(filter))}'` +
      (title ? ` title="${escapeHTML(title)}"` : '') + `>${escapeHTML(label)}</button>`;
  }

  function nodeDetails(d) {
    const rows = [];
    if (d.kind === 'cluster') {
      rows.push(['Type', d.clusterKind === 'role' ? 'Role bubble' : 'Site bubble']);
    } else if (d.kind === 'group') {
      rows.push(['Type', d.auto ? 'Group (auto /24)' : 'Group']);
      if (d.devices) rows.push(['Devices', formatCount(d.devices)]);
    } else if (d.kind === 'device') {
      rows.push(['Group', escapeHTML(d.group)]);
      if (d.addr && d.addr !== d.label) rows.push(['Address', escapeHTML(d.addr)]);
    }
    if (d.site) rows.push(['Site', escapeHTML(d.site)]);
    if (d.netRole) rows.push(['Network role', escapeHTML(d.netRole)]);
    if (d.ring) rows.push(['Ring', escapeHTML(d.ring)]);
    rows.push(['Bytes in', formatBytes(d.bytesIn)]);
    rows.push(['Bytes out', formatBytes(d.bytesOut)]);
    rows.push(['Peers', formatCount(d.peers)]);

    let html = `<h2>Details</h2><h3>${escapeHTML(d.label)}</h3>`;
    if (d.role) html += `<span class="tag ${d.role}">${d.role === 'server' ? 'Server' : 'Client'}</span>`;
    if (d.auto) html += '<span class="tag auto">auto /24</span>';
    if (d.scope === 'external') html += '<span class="tag external">external</span>';
    if (d.solo) html += '<span class="tag">only device in its subnet</span>';
    if (d.ports && d.ports.length) {
      html += d.ports.map((p) => `<span class="tag">${escapeHTML(p)}</span>`).join('');
    }

    html += '<div class="focus-actions">';
    if (d.kind === 'cluster') {
      html += focusButton('Only ' + d.label, { q: d.label, dir: 'any' },
        'Filters on the attribute value; works when it also appears in a name');
    } else if (d.kind === 'device') {
      html += focusButton('Only this device', { q: d.addr, dir: 'any' });
      html += focusButton('… as source', { q: d.addr, dir: 'src' });
      html += focusButton('… as destination', { q: d.addr, dir: 'dst' });
      html += focusButton('Only ' + d.group, { q: d.group, dir: 'any' }, 'Filter on the subnet');
      html += `<a class="nav-link" href="inventory.html#devices&addr=${encodeURIComponent(d.addr)}" target="_blank"
        title="Name it, add further addresses">Edit device ↗</a>`;
    } else {
      html += focusButton('Only this group', { q: d.group, dir: 'any' });
      html += focusButton('… as source', { q: d.group, dir: 'src' });
      html += focusButton('… as destination', { q: d.group, dir: 'dst' });
    }
    html += '</div>';

    html += '<dl class="kv">' + rows.map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join('') + '</dl>';
    return html;
  }

  const PATH_NAMES = {
    local: 'local (same subnet)',
    routed: 'routed without a firewall',
    firewall: 'through the firewall',
    internet: 'internet',
  };

  function edgeDetails(d) {
    const srcNode = cy.getElementById(d.source);
    const dstNode = cy.getElementById(d.target);
    const src = srcNode.data('label') || d.source;
    const dst = dstNode.data('label') || d.target;

    let html = `<h2>Details</h2><h3>${escapeHTML(src)} → ${escapeHTML(dst)}</h3>`;
    html += '<div class="focus-actions">';
    html += focusButton('Only ' + src, { q: srcNode.data('addr') || srcNode.data('group'), dir: 'src' });
    html += focusButton('Only ' + dst, { q: dstNode.data('addr') || dstNode.data('group'), dir: 'dst' });
    if (d.services && d.services.length) {
      html += focusButton('Only ' + d.services[0].name, { port: d.services[0].name });
    }
    html += '</div>';

    html += '<dl class="kv">' +
      `<dt>Bytes</dt><dd>${formatBytes(d.bytes)}</dd>` +
      `<dt>Packets</dt><dd>${formatCount(d.packets)}</dd>` +
      `<dt>Flows</dt><dd>${formatCount(d.flows)}</dd>` +
      '</dl>';
    if (d.paths) {
      const total = Object.values(d.paths).reduce((a, b) => a + b, 0) || 1;
      html += '<table class="svc-table"><thead><tr><th>Path</th><th>Share</th><th></th></tr></thead><tbody>';
      html += Object.entries(d.paths).sort((a, b) => b[1] - a[1]).map(([p, b]) =>
        `<tr><td>${escapeHTML(PATH_NAMES[p] || p)}</td><td>${Math.round(100 * b / total)} %</td>` +
        `<td>${focusButton('only', { filter: `Path = "${p}"` }, 'Show only this path')}</td></tr>`).join('');
      html += '</tbody></table>';
    }
    if (d.services && d.services.length) {
      html += '<table class="svc-table"><thead><tr><th>Service</th><th>Port</th><th>Bytes</th></tr></thead><tbody>';
      html += d.services.map((s) =>
        `<tr><td>${escapeHTML(s.name)}</td><td>${s.port || '–'}</td><td>${formatBytes(s.bytes)}</td></tr>`).join('');
      html += '</tbody></table>';
      if (d.services.some((s) => /\/high$/.test(s.name))) {
        html += '<p class="hint">high: no end is on a known port. <a href="inventory.html#services">Name the service</a></p>';
      }
    }
    return html;
  }

  function applyFocus(filter) {
    if ('filter' in filter) el.filter.value = filter.filter || '';
    if ('q' in filter) el.search.value = filter.q || '';
    if ('dir' in filter) el.dir.value = filter.dir || 'any';
    if ('port' in filter) el.port.value = filter.port || '';
    reload({ relayout: true });
  }

  el.details.addEventListener('click', (ev) => {
    const btn = ev.target.closest('button[data-focus]');
    if (!btn) return;
    applyFocus(JSON.parse(btn.dataset.focus));
  });

  /* ---------- Context menu ---------- */

  let ctxActions = [];

  function closeCtx() {
    el.ctx.hidden = true;
    ctxActions = [];
  }

  function openCtx(x, y, title, items) {
    ctxActions = items.filter((i) => i !== null);
    el.ctx.innerHTML = `<div class="ctx-title">${escapeHTML(title)}</div>` +
      ctxActions.map((item, i) =>
        item.separator ? '<hr>' : `<button type="button" data-i="${i}">${escapeHTML(item.label)}</button>`,
      ).join('');
    el.ctx.hidden = false;

    // Keep the menu inside the viewport.
    const box = el.ctx.getBoundingClientRect();
    el.ctx.style.left = Math.min(x, window.innerWidth - box.width - 8) + 'px';
    el.ctx.style.top = Math.min(y, window.innerHeight - box.height - 8) + 'px';
  }

  el.ctx.addEventListener('click', (ev) => {
    const btn = ev.target.closest('button[data-i]');
    if (!btn) return;
    const item = ctxActions[Number(btn.dataset.i)];
    closeCtx();
    if (item && item.run) item.run();
  });

  document.addEventListener('click', (ev) => {
    if (!el.ctx.hidden && !ev.target.closest('#ctx-menu')) closeCtx();
  });
  document.addEventListener('keydown', (ev) => {
    if (ev.key === 'Escape') closeCtx();
  });
  el.cy.addEventListener('contextmenu', (ev) => ev.preventDefault());

  const SEP = { separator: true };

  async function copyText(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast('Copied: ' + text);
    } catch {
      toast('Clipboard not available', 'warn');
    }
  }

  function toggleBubble(id) {
    if (!state.toggled.delete(id)) state.toggled.add(id);
    reload({ relayout: true });
  }

  function toggleGroup(group) {
    if (state.expanded.has(group)) state.expanded.delete(group);
    else state.expanded.add(group);
    reload({ relayout: true });
  }

  function nodeMenu(d) {
    const items = [];
    if (d.kind === 'cluster' && d.collapsed) {
      return [
        { label: 'Open ' + d.label, run: () => toggleBubble(d.id) },
        SEP,
        { label: 'Copy name', run: () => copyText(d.label) },
      ];
    }
    if (d.kind === 'cluster') {
      return [
        { label: 'Collapse ' + d.label, run: () => toggleBubble(d.id) },
        SEP,
        { label: 'Expand every group in here', run: () => expandCluster(d.id) },
        { label: 'Collapse every group in here', run: () => collapseCluster(d.id) },
        SEP,
        { label: 'Copy name', run: () => copyText(d.label) },
      ];
    }
    if (d.kind === 'group') {
      items.push({
        label: state.expanded.has(d.group) ? 'Collapse group' : 'Expand group',
        run: () => toggleGroup(d.group),
      });
      items.push(SEP);
      items.push({ label: 'Only this group', run: () => applyFocus({ q: d.group, dir: 'any' }) });
      items.push({ label: 'Only as source', run: () => applyFocus({ q: d.group, dir: 'src' }) });
      items.push({ label: 'Only as destination', run: () => applyFocus({ q: d.group, dir: 'dst' }) });
      items.push(SEP);
      items.push({ label: 'Copy group name', run: () => copyText(d.group) });
    } else {
      items.push({ label: 'Only this device', run: () => applyFocus({ q: d.addr, dir: 'any' }) });
      items.push({ label: 'Only as source', run: () => applyFocus({ q: d.addr, dir: 'src' }) });
      items.push({ label: 'Only as destination', run: () => applyFocus({ q: d.addr, dir: 'dst' }) });
      items.push(SEP);
      items.push({ label: 'Only subnet ' + d.group, run: () => applyFocus({ q: d.group, dir: 'any' }) });
      if (!d.solo) {
        items.push({ label: 'Collapse ' + d.group, run: () => toggleGroup(d.group) });
      }
      items.push(SEP);
      items.push({ label: 'Copy IP address', run: () => copyText(d.addr) });
    }
    items.push({
      label: 'Show flows in the table',
      run: () => showFlows(d.id),
    });
    return items;
  }

  function edgeMenu(d) {
    const src = cy.getElementById(d.source);
    const dst = cy.getElementById(d.target);
    const srcKey = src.data('addr') || src.data('group');
    const dstKey = dst.data('addr') || dst.data('group');
    const items = [
      { label: 'Only ' + (src.data('label') || srcKey) + ' as source', run: () => applyFocus({ q: srcKey, dir: 'src' }) },
      { label: 'Only ' + (dst.data('label') || dstKey) + ' as destination', run: () => applyFocus({ q: dstKey, dir: 'dst' }) },
    ];
    if (d.services && d.services.length) {
      items.push(SEP);
      for (const s of d.services.slice(0, 4)) {
        items.push({ label: 'Only service ' + s.name, run: () => applyFocus({ port: s.name }) });
      }
    }
    items.push(SEP);
    items.push({
      label: 'Show flows in the table',
      run: () => showFlows(d.id),
    });
    return items;
  }

  function backgroundMenu() {
    return [
      { label: 'Expand all', run: () => expandAll() },
      { label: 'Collapse all', run: () => collapseAll() },
      SEP,
      { label: 'Fit', run: () => fitView() },
      {
        label: 'Re-layout',
        run: () => {
          reload({ relayout: true, randomize: true });
        },
      },
      SEP,
      { label: 'Reset filters', run: () => resetFilters() },
    ];
  }

  // The diagram view uses the same menu, and the overview's focus to show
  // a node of a diagram in the graph.
  window.akvMenu = { open: openCtx, copy: copyText, focus: applyFocus, SEP };

  cy.on('cxttap', (ev) => {
    const pos = ev.originalEvent;
    const x = pos ? pos.clientX : 0;
    const y = pos ? pos.clientY : 0;
    if (ev.target === cy) {
      openCtx(x, y, 'Graph', backgroundMenu());
      return;
    }
    const d = ev.target.data();
    if (ev.target.isNode()) openCtx(x, y, d.label, nodeMenu(d));
    else openCtx(x, y, 'Edge', edgeMenu(d));
  });

  /* ---------- Flow table ---------- */

  const COLUMNS = [
    { key: 'srcAddr', label: 'Src IP', link: 'src' },
    { key: 'srcName', label: 'Src name' },
    { key: 'srcGroup', label: 'Src group', link: 'src' },
    { key: 'srcSite', label: 'Src site' },
    { key: 'srcRole', label: 'Src role' },
    { key: 'dstAddr', label: 'Dst IP', link: 'dst' },
    { key: 'dstName', label: 'Dst name' },
    { key: 'dstGroup', label: 'Dst group', link: 'dst' },
    { key: 'dstSite', label: 'Dst site' },
    { key: 'dstRole', label: 'Dst role' },
    { key: 'port', label: 'Port', num: true },
    { key: 'service', label: 'Service' },
    { key: 'proto', label: 'Proto' },
    { key: 'path', label: 'Path' },
    { key: 'bytes', label: 'Bytes', num: true, fmt: formatBytes },
    { key: 'packets', label: 'Packets', num: true, fmt: formatCount },
    { key: 'flows', label: 'Flows', num: true, fmt: formatCount },
  ];

  // Rows beyond this stay in memory for sorting and CSV but are kept out of
  // the DOM, where a few thousand of them cost more than the graph.
  const MAX_DOM_ROWS = 400;

  const DEFAULT_COLUMNS = ['srcAddr', 'srcGroup', 'dstAddr', 'dstGroup', 'port', 'service', 'bytes', 'flows'];

  if (!Array.isArray(state.columns)) state.columns = DEFAULT_COLUMNS.slice();

  // In group mode the server returns no addresses, so those columns would be
  // empty - they are replaced by the group columns.
  const ADDRESS_COLUMNS = ['srcAddr', 'srcName', 'dstAddr', 'dstName'];

  function visible() {
    let keys = state.columns;
    if (el.tableMode.value === 'group') {
      keys = keys.filter((k) => !ADDRESS_COLUMNS.includes(k));
      for (const k of ['srcGroup', 'dstGroup']) {
        if (!keys.includes(k)) keys = [k].concat(keys);
      }
    }
    return COLUMNS.filter((c) => keys.includes(c.key));
  }

  function tableParams() {
    const p = currentParams();
    p.set('by', el.tableMode.value);
    // Which groups are expanded only matters for by=view. Dropping it
    // elsewhere keeps the parameter string stable, so expanding a group does
    // not drag a full table reload along with it.
    if (el.tableMode.value !== 'view') p.delete('expanded');
    if (state.scope) p.set('filter', [p.get('filter'), state.scope.expr].filter(Boolean).join(' AND '));
    return p;
  }

  /* ---------- One connection in view ---------- */

  // The filter expression for one end of the flows drawn at a node.
  function endExpr(node, side) {
    const d = node.data();
    if (d.kind === 'device') return `${side}Addr = ${JSON.stringify(d.addr)}`;
    if (d.kind === 'group') return `${side}Group = ${JSON.stringify(d.group)}`;
    return node.union(node.ancestors()).map((n) =>
      `${side}${n.data('clusterKind') === 'role' ? 'Role' : 'Site'} = ${JSON.stringify(n.data('label'))}`).join(' AND ');
  }

  // The selected connection, or the node picked with "Show flows in the
  // table": the graph fades everything else and the table lists its flows.
  function currentScope() {
    const edge = cy.edges(':selected').first();
    if (edge.nonempty()) {
      return {
        id: edge.id(),
        label: `${edge.source().data('label')} → ${edge.target().data('label')}`,
        expr: `(${endExpr(edge.source(), 'Src')} AND ${endExpr(edge.target(), 'Dst')})`,
      };
    }
    const node = cy.nodes(':selected').filter((n) => n.id() === state.scopeNode).first();
    if (node.empty()) return null;
    return { id: node.id(), label: node.data('label'), expr: `((${endExpr(node, 'Src')}) OR (${endExpr(node, 'Dst')}))` };
  }

  function syncScope() {
    const before = state.scope ? state.scope.expr : '';
    state.scope = currentScope();
    if (!state.scope || state.scope.id !== state.scopeNode) state.scopeNode = null;
    spotlight();
    el.tableScope.hidden = !state.scope;
    el.tableScope.textContent = state.scope ? state.scope.label : '';
    if (state.tableOpen && before !== (state.scope ? state.scope.expr : '')) loadTable();
  }

  // What the scope keeps bright: its lines and the nodes they join.
  function scopeElements() {
    const ele = cy.getElementById(state.scope.id);
    const lines = ele.isEdge() ? ele : ele.union(ele.descendants()).connectedEdges();
    return lines.union(lines.connectedNodes()).union(ele);
  }

  function spotlight() {
    cy.batch(() => {
      cy.elements().removeClass('faded');
      if (!state.scope) return;
      const bright = scopeElements();
      // A faded parent fades its children, so the hulls around stay too.
      const keep = bright.union(bright.nodes().ancestors()).union(bright.nodes().descendants());
      cy.elements().difference(keep).addClass('faded');
    });
  }

  // showFlows lists the flows of a node or line and brings it into view,
  // without a new filter: the graph stays as it is.
  function showFlows(id) {
    const ele = cy.getElementById(id);
    if (ele.empty()) return;
    state.scopeNode = ele.isNode() ? id : null;
    cy.elements(':selected').unselect();
    ele.select();
    syncScope();
    if (!state.tableOpen) setTableOpen(true);
    const eles = scopeElements();
    cy.stop();
    cy.animate({ fit: { eles, padding: 80 } }, {
      duration: 300,
      complete: () => {
        if (cy.zoom() > MAX_FIT_ZOOM) {
          cy.zoom({ level: MAX_FIT_ZOOM, renderedPosition: { x: cy.width() / 2, y: cy.height() / 2 } });
        }
      },
    });
  }

  el.tableScope.addEventListener('click', () => cy.elements(':selected').unselect());

  function renderColumnMenu() {
    el.colMenu.innerHTML = COLUMNS.map((c) =>
      `<label><input type="checkbox" value="${c.key}"${state.columns.includes(c.key) ? ' checked' : ''}>` +
      `<span>${escapeHTML(c.label)}</span></label>`).join('');
  }

  function sortRows(rows) {
    const { key, desc } = state.sort;
    const col = COLUMNS.find((c) => c.key === key);
    const out = rows.slice();
    out.sort((a, b) => {
      const av = a[key], bv = b[key];
      let cmp;
      if (col && (col.num || typeof av === 'number')) cmp = (av || 0) - (bv || 0);
      else cmp = String(av || '').localeCompare(String(bv || ''), 'en');
      return desc ? -cmp : cmp;
    });
    return out;
  }

  function renderTable(table) {
    const cols = visible();
    if (table && table.meta) {
      const m = table.meta;
      el.tableCount.textContent =
        `${formatCount(m.rows)} rows · ${formatBytes(m.totalBytes)}` + (m.truncated ? ' · truncated' : '');
    }

    el.flowsHead.innerHTML = '<tr>' + cols.map((c) => {
      const active = state.sort.key === c.key;
      const arrow = active ? `<span class="arrow">${state.sort.desc ? '▼' : '▲'}</span>` : '';
      return `<th data-key="${c.key}"${c.num ? ' class="num"' : ''}>${escapeHTML(c.label)} ${arrow}</th>`;
    }).join('') + '</tr>';

    const all = sortRows(state.rows);
    const rows = all.slice(0, MAX_DOM_ROWS);
    if (rows.length === 0) {
      el.flowsBody.innerHTML =
        `<tr><td colspan="${cols.length}" class="table-empty">No flows in this window.</td></tr>`;
      return;
    }

    const cell = (row, c) => {
      const raw = row[c.key];
      const text = c.fmt ? c.fmt(raw) : String(raw ?? '');
      const cls = c.num ? ' class="num"' : '';
      if (c.link && raw) {
        return `<td${cls}><span class="link" data-q="${escapeHTML(raw)}" data-dir="${c.link}">${escapeHTML(text)}</span></td>`;
      }
      return `<td${cls}>${escapeHTML(text)}</td>`;
    };

    let html = '';
    if (el.groupBy.checked) {
      // One header row per source subnet, with its total.
      const groups = new Map();
      for (const row of rows) {
        const key = row.srcGroup || '(no group)';
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(row);
      }
      const ordered = [...groups.entries()].sort((a, b) => sum(b[1], 'bytes') - sum(a[1], 'bytes'));
      for (const [name, list] of ordered) {
        html += `<tr class="group-head"><td colspan="${cols.length}">` +
          `${escapeHTML(name)} <span class="sub">· ${formatCount(list.length)} rows · ` +
          `${formatBytes(sum(list, 'bytes'))}</span></td></tr>`;
        html += list.map((row) => '<tr class="data">' + cols.map((c) => cell(row, c)).join('') + '</tr>').join('');
      }
    } else {
      html = rows.map((row) => '<tr class="data">' + cols.map((c) => cell(row, c)).join('') + '</tr>').join('');
    }
    if (all.length > rows.length) {
      html += `<tr><td colspan="${cols.length}" class="table-empty">` +
        `Showing the top ${formatCount(rows.length)} of ${formatCount(all.length)} rows. ` +
        `Narrow the filter, or use CSV for the full set.</td></tr>`;
    }
    el.flowsBody.innerHTML = html;
  }

  function sum(rows, key) {
    let total = 0;
    for (const r of rows) total += Number(r[key]) || 0;
    return total;
  }

  async function loadTable() {
    const query = tableParams().toString();
    state.tableQuery = query;
    try {
      const body = await api('GET', 'api/flows?' + query);
      if (state.tableQuery !== query) return; // another one was asked for since
      state.rows = body.rows || [];
      state.lastTableQuery = query;
      renderTable(body);
    } catch (err) {
      toast(err.message, 'error');
    }
  }

  function setTableOpen(open) {
    state.tableOpen = open;
    save('tableOpen', open);
    el.tablePanel.classList.toggle('open', open);
    el.tableBtn.setAttribute('aria-expanded', String(open));
    cy.resize();
    drawRings();
    if (open) loadTable();
  }

  // Drag the handle on the top edge to resize the table.
  const MIN_TABLE = 120;

  function setTableHeight(px) {
    const max = Math.max(MIN_TABLE, window.innerHeight - 220);
    const height = Math.round(Math.min(max, Math.max(MIN_TABLE, px)));
    state.tableHeight = height;
    el.tablePanel.style.setProperty('--table-height', height + 'px');
    cy.resize();
    drawRings();
    return height;
  }

  el.tableResize.addEventListener('pointerdown', (ev) => {
    if (!state.tableOpen) return;
    ev.preventDefault();
    el.tableResize.setPointerCapture(ev.pointerId);
    const startY = ev.clientY;
    const startHeight = el.tablePanel.getBoundingClientRect().height;

    const onMove = (move) => setTableHeight(startHeight + (startY - move.clientY));
    const onUp = () => {
      el.tableResize.removeEventListener('pointermove', onMove);
      el.tableResize.removeEventListener('pointerup', onUp);
      save('tableHeight', state.tableHeight);
      // Re-fit once at the end, otherwise the graph keeps its old zoom in
      // the resized canvas.
      fitView();
    };
    el.tableResize.addEventListener('pointermove', onMove);
    el.tableResize.addEventListener('pointerup', onUp);
  });

  // Double-click on the handle toggles between the stored size and compact.
  el.tableResize.addEventListener('dblclick', () => {
    save('tableHeight', setTableHeight(state.tableHeight > MIN_TABLE + 40 ? MIN_TABLE : 380));
    fitView();
  });

  el.tableBtn.addEventListener('click', () => setTableOpen(!state.tableOpen));
  el.tableMode.addEventListener('change', loadTable);
  el.groupBy.addEventListener('change', () => renderTable(null));

  el.flowsHead.addEventListener('click', (ev) => {
    const th = ev.target.closest('th[data-key]');
    if (!th) return;
    const key = th.dataset.key;
    if (state.sort.key === key) state.sort.desc = !state.sort.desc;
    else state.sort = { key, desc: true };
    renderTable(null);
  });

  el.flowsBody.addEventListener('click', (ev) => {
    const link = ev.target.closest('.link');
    if (!link) return;
    applyFocus({ q: link.dataset.q, dir: link.dataset.dir });
  });

  el.colsBtn.addEventListener('click', () => {
    el.colMenu.hidden = !el.colMenu.hidden;
    if (!el.colMenu.hidden) renderColumnMenu();
  });

  el.colMenu.addEventListener('change', (ev) => {
    const box = ev.target;
    if (box.checked) {
      if (!state.columns.includes(box.value)) state.columns.push(box.value);
    } else {
      state.columns = state.columns.filter((k) => k !== box.value);
    }
    // Keep the canonical column order.
    state.columns = COLUMNS.map((c) => c.key).filter((k) => state.columns.includes(k));
    save('columns', state.columns);
    renderTable(null);
  });

  document.addEventListener('click', (ev) => {
    if (!el.colMenu.hidden && !ev.target.closest('.menu')) el.colMenu.hidden = true;
  });

  el.csv.addEventListener('click', () => {
    const p = tableParams();
    p.set('cols', visible().map((c) => c.key).join(','));
    const a = document.createElement('a');
    a.href = 'api/flows.csv?' + p.toString();
    a.download = '';
    document.body.appendChild(a);
    a.click();
    a.remove();
  });

  /* ---------- Graph interaction ---------- */

  cy.on('tap', 'node[kind = "group"]', (ev) => {
    ev.target.select();
    toggleGroup(ev.target.data('group'));
  });

  // Bubbles: a click opens a collapsed one, a double click closes an open
  // one (a single click inside an open bubble is mostly meant for panning).
  cy.on('tap', 'node[kind = "cluster"][?collapsed]', (ev) => toggleBubble(ev.target.id()));
  cy.on('dbltap', 'node[kind = "cluster"][!collapsed]', (ev) => toggleBubble(ev.target.id()));

  cy.on('dbltap', 'node[kind = "device"]', (ev) => {
    const group = ev.target.data('group');
    if (!state.expanded.delete(group)) return;
    reload({ relayout: true });
  });

  // Picking another element unselects first: look once both have happened.
  let scopeTimer = null;
  cy.on('select unselect', () => {
    refreshDetails();
    clearTimeout(scopeTimer);
    scopeTimer = setTimeout(syncScope, 0);
  });
  // Dim every edge that does not touch the hovered node, so the arrows
  // crossing an expanded group are distinguishable from those ending in it.
  cy.on('mouseover', 'node', (ev) => {
    const own = ev.target.union(ev.target.descendants()).connectedEdges();
    own.addClass('highlight');
    cy.edges().difference(own).addClass('dim');
  });

  cy.on('mouseout', 'node', () => {
    cy.edges().removeClass('highlight').removeClass('dim');
  });

  cy.on('mouseover', 'edge', (ev) => ev.target.addClass('labelled'));
  cy.on('mouseout', 'edge', (ev) => ev.target.removeClass('labelled'));

  /* ---------- Controls ---------- */

  // Expand or collapse everything inside one bubble.
  function expandCluster(id) {
    const groups = cy.getElementById(id).descendants('[kind = "group"]');
    groups.forEach((n) => state.expanded.add(n.data('group')));
    reload({ relayout: true });
  }

  function collapseCluster(id) {
    const groups = cy.getElementById(id).descendants('[kind = "group"]');
    groups.forEach((n) => state.expanded.delete(n.data('group')));
    reload({ relayout: true });
  }

  function expandAll() {
    for (const g of state.expandable) state.expanded.add(g);
    reload({ relayout: true });
  }

  function collapseAll() {
    state.expanded.clear();
    state.toggled.clear();
    reload({ relayout: true });
  }

  function fitView() {
    cy.fit(undefined, 50);
    capZoom();
    drawRings();
  }

  function resetFilters() {
    el.form.reset();
    el.filter.value = '';
    if (tpl) tpl.set([]);
    showFilterError(null);
    el.auto.checked = state.auto;
    el.ringMode.value = state.ringMode;
    el.clusterMode.value = state.clusterMode;
    el.labelMode.value = state.labelMode;
    state.expanded.clear();
    state.toggled.clear();
    renderChips();
    reload({ relayout: true });
  }

  el.form.addEventListener('submit', (ev) => {
    ev.preventDefault();
    reload({ relayout: true });
  });

  const debounced = new WeakMap();
  for (const input of [el.search, el.port]) {
    input.addEventListener('input', () => {
      clearTimeout(debounced.get(input));
      debounced.set(input, setTimeout(() => reload({ relayout: true }), 400));
    });
  }

  for (const input of [el.dir, el.window]) {
    input.addEventListener('change', () => reload({ relayout: true }));
  }

  el.ringMode.addEventListener('change', () => {
    state.ringMode = el.ringMode.value;
    save('ringMode', state.ringMode);
    reload({ relayout: true });
  });

  el.labelMode.addEventListener('change', () => {
    state.labelMode = el.labelMode.value;
    save('labelMode', state.labelMode);
    reload({});
  });

  el.clusterMode.addEventListener('change', () => {
    state.clusterMode = el.clusterMode.value;
    save('clusterMode', state.clusterMode);
    state.toggled.clear(); // the bubbles are others now
    reload({ relayout: true, randomize: true });
  });

  el.reset.addEventListener('click', resetFilters);
  el.collapseAll.addEventListener('click', collapseAll);
  el.expandAll.addEventListener('click', expandAll);
  el.fit.addEventListener('click', fitView);
  el.relayout.addEventListener('click', () => {
    reload({ relayout: true, randomize: true });
  });

  el.chips.addEventListener('click', (ev) => {
    const btn = ev.target.closest('button.chip');
    if (!btn) return;
    state.expanded.delete(btn.dataset.group);
    reload({ relayout: true });
  });

  el.auto.addEventListener('change', () => {
    state.auto = el.auto.checked;
    state.nextRefresh = Date.now() + REFRESH_MS;
    if (!state.auto) el.countdown.textContent = '';
  });

  setInterval(() => {
    if (!state.auto) return;
    const left = Math.max(0, state.nextRefresh - Date.now());
    el.countdown.textContent = '· ' + Math.ceil(left / 1000) + ' s';
    if (left === 0 && !state.inFlight) reload({});
  }, 1000);

  /* ---------- Start ---------- */

  async function boot() {
    el.ringMode.value = state.ringMode;
    el.clusterMode.value = state.clusterMode;
    el.labelMode.value = state.labelMode;
    el.tablePanel.classList.toggle('open', state.tableOpen);
    el.tableBtn.setAttribute('aria-expanded', String(state.tableOpen));
    setTableHeight(state.tableHeight);
    renderColumnMenu();

    try {
      const [health, services, filterFields] = await Promise.all([
        api('GET', 'api/health'),
        api('GET', 'api/services'),
        api('GET', 'api/filter/fields'),
      ]);
      el.filterFields.innerHTML = filterFields
        .map((f) => `<code title="${escapeHTML(f.kind)}">${escapeHTML(f.name)}</code>`)
        .join(' ');
      if (!el.mode.textContent) el.mode.textContent = 'v' + health.version + (health.mode === 'demo' ? ' · demo data' : '');
      el.services.innerHTML = services
        .map((s) => `<option value="${escapeHTML(s.name)}">${s.port}${s.addr ? ' on ' + escapeHTML(s.addr) : ''}</option>`)
        .join('');
    } catch {
      el.mode.textContent = 'Backend unreachable';
    }

    if (tpl) await tpl.ready().catch(() => {});
    readURLState();
    state.nextRefresh = Date.now() + REFRESH_MS;
    await reload({ relayout: true });
  }

  boot();
})();
