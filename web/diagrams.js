// Diagram builder. One tab per communication diagram. Start with one
// object; its neighbours sit on rings around the diagram (internal, then
// internet). Double-click a neighbour to pull it in with all its ports, or
// click a connection and pick the ports that matter. Diagrams and custom
// objects are stored on the server (/api/diagrams, /api/objects); the open tab
// and view stay in the browser. The data is /api/flows at device level.
(() => {
  'use strict';

  const { $, esc, bytes, api } = Kit;
  const toast = (msg) => Kit.toast(msg, 'dg-toast');
  const lc = (s) => String(s ?? '').toLowerCase();
  const AUTO_GROUP = 0.8; // share of a network's devices that makes it one box

  /* ---------- persisted state ---------- */

  // Last version written to the server per diagram, to send only changes.
  const UI_KEY = 'akvarelo:dg-ui';
  const store = (() => {
    try { return { ...JSON.parse(localStorage.getItem(UI_KEY)), tabs: [] }; } catch (_) { return { tabs: [] }; }
  })();
  const norm = (t) => {
    t.members ||= []; t.ports ||= {}; t.open ||= []; t.override ||= {}; t.pos ||= {};
    t.ignored ||= { nodes: [], links: [] };
    return t;
  };
  const saved = new Map();
  let saveTimer = null;

  function flush(keepalive) {
    clearTimeout(saveTimer); saveTimer = null;
    const ids = new Set();
    for (const t of store.tabs) {
      ids.add(t.id);
      const json = JSON.stringify(t);
      if (saved.get(t.id) === json) continue;
      saved.set(t.id, json);
      api('PUT', 'api/diagrams/' + encodeURIComponent(t.id), { name: t.name, data: t }, { keepalive })
        .catch((err) => { saved.delete(t.id); toast('Saving failed: ' + err.message); });
    }
    for (const id of [...saved.keys()]) {
      if (ids.has(id)) continue;
      saved.delete(id);
      api('DELETE', 'api/diagrams/' + encodeURIComponent(id), undefined, { keepalive })
        .catch((err) => toast('Deleting failed: ' + err.message));
    }
  }
  const save = () => {
    localStorage.setItem(UI_KEY, JSON.stringify({ active: store.active, view: store.view }));
    clearTimeout(saveTimer);
    saveTimer = setTimeout(flush, 300);
  };
  window.addEventListener('pagehide', () => { if (saveTimer) flush(true); if (objTimer) flushObjects(true); });

  const tab = () => store.tabs.find((t) => t.id === store.active);

  function newTab(name) {
    // ports: canonical edge "src>dst" -> included port ids ("tcp/445")
    // pos: saved node positions, ring: centre and radii; both keep the layout
    // still while the diagram grows.
    const t = { id: 't' + Date.now().toString(36), name, members: [], open: [], override: {}, ports: {}, pos: {}, ring: null, ignored: { nodes: [], links: [] } };
    store.tabs.push(t);
    store.active = t.id;
    save();
    return t;
  }

  /* ---------- flow data ---------- */

  const data = { rows: [], devices: new Map(), groups: new Map() };
  let win = localStorage.getItem('akvarelo:dg-window') || '24h';

  function isPrivate(addr) {
    if (addr.includes(':')) return /^(fc|fd|fe8|::1$)/i.test(addr);
    const [a, b] = addr.split('.').map(Number);
    return a === 10 || a === 127 || (a === 172 && b >= 16 && b <= 31) ||
      (a === 192 && b === 168) || (a === 169 && b === 254) || (a === 100 && b >= 64 && b <= 127);
  }

  // The filter is global for the page, like the graph's sidebar.
  const filt = (() => {
    try { return { port: '', hide: '', expr: '', tpl: [], ...JSON.parse(localStorage.getItem('akvarelo:dg-filter')) }; }
    catch (_) { return { port: '', hide: '', expr: '', tpl: [] }; }
  })();

  let tpl = null; // filter templates, see bind()

  // filterExpr turns "Hide" and the advanced text into one expression.
  function filterExpr() {
    const parts = [];
    const tokens = filt.hide.split(',').map((x) => x.trim()).filter(Boolean);
    const ports = tokens.filter((x) => /^\d+$/.test(x));
    const names = tokens.filter((x) => !/^\d+$/.test(x));
    if (names.length) parts.push(`Service NOT IN (${names.map((x) => JSON.stringify(x)).join(', ')})`);
    if (ports.length) parts.push(`Port NOT IN (${ports.join(', ')})`);
    if (tpl && tpl.expr()) parts.push(tpl.expr());
    if (filt.expr.trim()) parts.push(`(${filt.expr.trim()})`);
    return parts.join(' AND ');
  }

  let loading = 0;
  async function loadFlows() {
    loading++;
    $('dg-spinner').hidden = false;
    try { return await loadFlowsInner(); } finally { if (--loading === 0) $('dg-spinner').hidden = true; }
  }

  async function loadFlowsInner() {
    $('dg-status').textContent = 'loading …';
    const q = new URLSearchParams({ by: 'device', limit: '5000', window: win });
    if (filt.port.trim()) q.set('port', filt.port.trim());
    const expr = filterExpr();
    if (expr) q.set('filter', expr);
    $('dg-filter-on').hidden = !(filt.port.trim() || expr);
    const body = await api('GET', 'api/flows?' + q);
    data.rows = body.rows;
    data.devices = new Map();
    data.groups = new Map();
    const note = (addr, name, group) => {
      if (!data.devices.has(addr)) data.devices.set(addr, { addr, name, group, internal: isPrivate(addr) });
      if (!data.groups.has(group)) data.groups.set(group, new Set());
      data.groups.get(group).add(addr);
    };
    for (const r of data.rows) {
      note(r.srcAddr, r.srcName, r.srcGroup);
      note(r.dstAddr, r.dstName, r.dstGroup);
    }
    $('dg-status').textContent = `${data.rows.length} device pairs · ${data.devices.size} devices` +
      (body.meta && body.meta.truncated ? ' · truncated!' : '');
    carryPorts();
    // Browsers show the option label more prominently than the value, so the
    // label carries the name as well.
    fillObjectList();
  }

  function fillObjectList() {
    $('objects').innerHTML =
      objects.map((o) => `<option value="${esc(o.name)}" label="${esc(o.name)} · custom object">`).join('') +
      [...data.groups.keys()].sort().filter((g) => data.groups.get(g).size > 1)
        .map((g) => `<option value="${esc(g)}" label="${esc(g)} · network, ${data.groups.get(g).size} devices">`).join('') +
      [...data.devices.values()].sort((a, b) => (lc(a.name || a.addr) < lc(b.name || b.addr) ? -1 : 1))
        .map((d) => `<option value="${esc(d.name || d.addr)}" label="${esc([d.name, d.addr, d.group].filter(Boolean).join(' · '))}">`).join('');
  }

  function resolve(text) {
    const t = lc(text.trim());
    if (!t) return null;
    for (const o of objects) if (lc(o.name) === t) return 'obj:' + o.id;
    for (const g of data.groups.keys()) if (lc(g) === t && data.groups.get(g).size > 1) return 'grp:' + g;
    for (const d of data.devices.values()) if (lc(d.name) === t || d.addr === t) return 'dev:' + d.addr;
    return null;
  }

  const devLabel = (addr) => { const d = data.devices.get(addr); return (d && d.name) || addr; };
  const pid = (r) => `${r.proto}/${r.port}`;
  const plabel = (r) => {
    if (!r.port) return r.proto.toUpperCase() + (/\/high$/.test(r.service) ? '/high' : '');
    const svc = r.service && r.service.toLowerCase() !== `${r.proto}/${r.port}`.toLowerCase() ? ' ' + r.service : '';
    return `${r.proto.toUpperCase()}/${r.port}${svc}`;
  };

  // A port that gets a name (Settings, Device services) leaves "high ports"
  // (tcp/0) and may turn the connection round; a random high port saved from
  // an old window is tcp/0 now. What was picked stays picked: once per
  // connection and port, so it can be unpicked again.
  function carryPorts() {
    let changed = false;
    for (const t of store.tabs) {
      const memberOf = memberFn(t);
      const now = new Map(); // connection -> its ports in this window
      const check = new Map();
      for (const r of data.rows) {
        const s = memberOf(r.srcAddr, r); const d = memberOf(r.dstAddr, r);
        if (!s || !d) continue;
        const canon = s.canon + '>' + d.canon;
        const back = d.canon + '>' + s.canon;
        for (const k of [canon, back]) now.set(k, (now.get(k) || new Set()).add(pid(r)));
        if (r.named || (!r.port && /^(tcp|udp)$/.test(r.proto))) check.set(canon + ' ' + pid(r), { canon, back, r });
      }
      const moved = new Set(t.moved);
      for (const [key, { canon, back, r }] of check) {
        if (moved.has(key)) continue;
        const picked = [...(t.ports[canon] || []), ...(t.ports[back] || [])];
        const was = picked.some((p) => {
          const [proto, port] = p.split('/');
          if (proto !== r.proto || p === pid(r)) return false;
          return r.port ? port === '0' : Number(port) >= 32768 && !now.get(canon).has(p);
        });
        if (!was) continue;
        moved.add(key);
        t.moved = [...moved];
        t.ports[canon] = [...new Set([...(t.ports[canon] || []), pid(r)])];
        changed = true;
      }
    }
    if (changed) save();
  }
  const portSummary = (ports) => ports.map((p) => esc(p.label)).join(', ');

  /* ---------- custom objects ----------
     Global across tabs: { id, name, match: [...], ports: [...] }. A device
     that matches (on a matching port, if ports are given) is drawn as the
     object instead of as itself or its network. */

  const objects = [];
  let objTimer = null;
  function flushObjects(keepalive) {
    clearTimeout(objTimer); objTimer = null;
    api('PUT', 'api/objects', objects, { keepalive }).catch((err) => toast('Saving objects failed: ' + err.message));
  }
  const saveObjects = () => { clearTimeout(objTimer); objTimer = setTimeout(flushObjects, 300); };

  // loadState fetches diagrams and objects.
  async function loadState() {
    const [list, objs] = await Promise.all([api('GET', 'api/diagrams?full=1'), api('GET', 'api/objects')]);
    objects.splice(0, objects.length, ...objs);
    for (const d of list) {
      const t = norm(d.data);
      saved.set(t.id, JSON.stringify(t));
      store.tabs.push(t);
    }
  }
  // Objects can be switched off one by one (o.off) or all at once. An object
  // that is off swallows nothing and its box leaves the diagrams.
  let objsOn = localStorage.getItem('akvarelo:dg-objects-on') !== 'false';
  const objActive = (o) => objsOn && !o.off;
  const objById = (id) => objects.find((o) => o.id === id);

  function ip4(a) {
    const p = String(a).split('.');
    if (p.length !== 4 || p.some((x) => !/^\d{1,3}$/.test(x))) return null;
    return p.reduce((n, x) => n * 256 + Number(x), 0);
  }

  function tokenMatches(tok, dev) {
    const t = lc(tok.trim());
    if (!t) return false;
    if (t === 'external') return !dev.internal;
    if (t === 'internal') return dev.internal;
    if (t.startsWith('group:')) return lc(dev.group) === t.slice(6).trim();
    const [base, bits] = t.split('/');
    if (bits !== undefined && ip4(base) !== null) {
      const a = ip4(dev.addr);
      if (a === null) return false;
      const div = 2 ** (32 - Number(bits));
      return Math.floor(a / div) === Math.floor(ip4(base) / div);
    }
    if (ip4(t) !== null || t.includes(':')) return dev.addr === t;
    const re = new RegExp('^' + t.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.') + '$');
    return re.test(lc(dev.name)) || re.test(dev.addr);
  }

  function portMatches(tok, r) {
    const t = lc(tok.trim());
    if (/^\d+$/.test(t)) return r.port === Number(t);
    if (t.includes('/')) return pid(r) === t;
    return lc(r.service) === t;
  }

  function objectFor(addr, r) {
    const dev = data.devices.get(addr);
    if (!dev || !r) return null;
    for (const o of objects) {
      if (!objActive(o)) continue;
      if (o.match.some((m) => tokenMatches(m, dev)) && (!o.ports.length || o.ports.some((p) => portMatches(p, r)))) return o;
    }
    return null;
  }

  // objectMembers lists the devices the object takes in the loaded window.
  function objectMembers(o) {
    const out = new Set();
    for (const r of data.rows) {
      for (const a of [r.srcAddr, r.dstAddr]) if (objectFor(a, r) === o) out.add(a);
    }
    return [...out];
  }

  // An object counts as internet when any match points outside RFC 1918.
  const objInternal = (o) => !o.match.some((m) => {
    const t = lc(m.trim());
    if (t === 'external') return true;
    const b = t.split('/')[0];
    return ip4(b) !== null && !isPrivate(b);
  });

  /* ---------- view model ---------- */

  // memberFn returns where a device sits in a diagram: its drawn node id and
  // its canonical id (the member key, i.e. the network even when it is open).
  function memberFn(t) {
    const members = new Set(t.members);
    const open = new Set(t.open);
    return (addr, r) => {
      if (members.has('dev:' + addr)) return { id: 'dev:' + addr, canon: 'dev:' + addr };
      const o = objectFor(addr, r);
      if (o) {
        const k = 'obj:' + o.id;
        if (!members.has(k)) return null;
        return open.has(k) ? { id: 'dev:' + addr, parent: k, canon: k } : { id: k, canon: k };
      }
      const g = data.devices.get(addr)?.group;
      if (members.has('grp:' + g)) {
        return open.has(g) ? { id: 'dev:' + addr, parent: 'grp:' + g, canon: 'grp:' + g } : { id: 'grp:' + g, canon: 'grp:' + g };
      }
      return null;
    };
  }

  // elsewhere maps row index -> names of the other diagrams that already
  // include that row's port.
  function elsewhere(current) {
    const by = new Map();
    for (const t of store.tabs) {
      if (t === current) continue;
      const m = memberFn(t);
      data.rows.forEach((r, i) => {
        const s = m(r.srcAddr, r); const d = m(r.dstAddr, r);
        if (!s || !d) return;
        const inc = t.ports[s.canon + '>' + d.canon];
        if (inc && inc.includes(pid(r))) {
          if (!by.has(i)) by.set(i, new Set());
          by.get(i).add(t.name);
        }
      });
    }
    return by;
  }

  // scope: "members" (connections inside the diagram), "neighbours" (also
  // to devices outside), "all" (also connections between outside devices,
  // to find traffic that bypasses the diagram, e.g. DNS not to the DCs).
  function build(t, scope) {
    const memberOf = memberFn(t);
    const members = new Set(t.members);
    const open = new Set(t.open);
    const used = elsewhere(t);

    // Outside devices that talk to the diagram, per network.
    const talk = new Map();
    for (const r of data.rows) {
      const s = memberOf(r.srcAddr, r); const d = memberOf(r.dstAddr, r);
      if (s && d) continue;
      if (!s && !d && scope !== 'all') continue;
      for (const out of [s ? null : r.srcAddr, d ? null : r.dstAddr]) {
        if (!out || objectFor(out, r)) continue;
        const g = data.devices.get(out).group;
        if (!talk.has(g)) talk.set(g, new Set());
        talk.get(g).add(out);
      }
    }
    const outsideSize = (g) => [...data.groups.get(g)].filter((a) => !memberOf(a)).length;
    const modeCache = new Map();
    const modeOf = (g) => {
      if (!modeCache.has(g)) {
        const size = outsideSize(g);
        let mode = size > 1 && (talk.get(g)?.size || 0) / size >= AUTO_GROUP ? 'group' : 'devices';
        if (t.override[g] && size > 1) mode = t.override[g];
        modeCache.set(g, mode);
      }
      return modeCache.get(g);
    };

    const nodes = new Map();
    const addNode = (id, d) => { if (!nodes.has(id)) nodes.set(id, { id, ...d }); };
    const groupInternal = (g) => [...(data.groups.get(g) || [])].some((a) => data.devices.get(a).internal);

    for (const key of t.members) {
      if (key.startsWith('obj:')) {
        const o = objById(key.slice(4));
        if (!o || !objActive(o)) continue;
        if (!open.has(key)) {
          addNode(key, { label: o.name, kind: 'member', obj: o.id, internal: objInternal(o) });
          continue;
        }
        addNode(key, { label: o.name, kind: 'member', obj: o.id, open: true, internal: objInternal(o) });
        for (const a of objectMembers(o)) {
          if (members.has('dev:' + a)) continue;
          const dev = data.devices.get(a);
          addNode('dev:' + a, { label: devLabel(a), kind: 'member', addr: a, group: dev?.group, parent: key, inGroup: true, openKey: key, internal: dev ? dev.internal : true });
        }
      } else if (key.startsWith('dev:')) {
        const addr = key.slice(4);
        const dev = data.devices.get(addr);
        addNode(key, { label: devLabel(addr), kind: 'member', addr, group: dev?.group, internal: dev ? dev.internal : true });
      } else {
        const g = key.slice(4);
        const devs = [...(data.groups.get(g) || [])].filter((a) => !members.has('dev:' + a));
        if (open.has(g)) {
          addNode(key, { label: g, kind: 'member', group: g, open: true, internal: true });
          for (const a of devs) addNode('dev:' + a, { label: devLabel(a), kind: 'member', addr: a, group: g, parent: key, inGroup: true, openKey: g });
        } else {
          addNode(key, { label: `${g} (${devs.length})`, kind: 'member', group: g, internal: groupInternal(g) });
        }
      }
    }

    const neighbourOf = (addr) => {
      const dev = data.devices.get(addr);
      if (modeOf(dev.group) === 'group') {
        const id = 'grp:' + dev.group;
        addNode(id, {
          label: `${dev.group} (${talk.get(dev.group).size}/${outsideSize(dev.group)})`,
          kind: 'neighbour', group: dev.group, internal: groupInternal(dev.group),
        });
        return { id, canon: id };
      }
      const id = 'dev:' + addr;
      addNode(id, { label: devLabel(addr), kind: 'neighbour', addr, group: dev.group, internal: dev.internal });
      return { id, canon: id };
    };

    const ignoredNodes = new Set(t.ignored.nodes);
    const ignoredLinks = new Set(t.ignored.links);
    // outsideOf: the neighbour node for a device outside the diagram.
    const outsideOf = (addr, r) => {
      const o = objectFor(addr, r);
      if (o) {
        const id = 'obj:' + o.id;
        addNode(id, { label: o.name, kind: 'neighbour', obj: o.id, internal: objInternal(o) });
        return { id, canon: id, member: false };
      }
      return { ...neighbourOf(addr), member: false };
    };

    const objDevices = new Map(); // object node id -> devices it swallowed here
    const edges = new Map(); // drawn edges
    const links = new Map(); // canonical edges: what port choices attach to
    const portEntry = (m, r, i, included) => {
      const k = pid(r);
      if (!m.has(k)) m.set(k, { id: k, label: plabel(r), proto: r.proto, port: r.port, bytes: 0, included, elsewhere: new Set() });
      const p = m.get(k);
      // the same port can have a name on one device and another on the next
      if (r.service && !p.label.toLowerCase().includes(lc(r.service)) && r.port) p.label += ', ' + r.service;
      p.bytes += r.bytes;
      for (const n of used.get(i) || []) p.elsewhere.add(n);
    };

    data.rows.forEach((r, i) => {
      let s = memberOf(r.srcAddr, r); let d = memberOf(r.dstAddr, r);
      const other = !s && !d;
      if (other && scope !== 'all') return;
      const inside = !!(s && d);
      if (!inside && scope === 'members') return;
      if (!s) s = outsideOf(r.srcAddr, r);
      if (!d) d = outsideOf(r.dstAddr, r);
      if (s.canon === d.canon && s.id === d.id) return;
      if (!inside && ignoredNodes.has(s.member === false ? s.id : d.id)) return;
      if (other && ignoredNodes.has(d.id)) return;

      const canon = s.canon + '>' + d.canon;
      if (ignoredLinks.has(canon)) return;
      for (const [end, addr] of [[s, r.srcAddr], [d, r.dstAddr]]) {
        if (!end.canon.startsWith('obj:')) continue;
        if (!objDevices.has(end.canon)) objDevices.set(end.canon, new Map());
        const m = objDevices.get(end.canon);
        if (!m.has(addr)) m.set(addr, { addr, bytes: 0, ports: new Set() });
        m.get(addr).bytes += r.bytes;
        m.get(addr).ports.add(plabel(r));
      }
      const included = inside && (t.ports[canon] || []).includes(pid(r));
      if (!links.has(canon)) links.set(canon, { canon, source: s.canon, target: d.canon, inside, ports: new Map(), paths: new Map(), pairs: [] });
      const l = links.get(canon);
      portEntry(l.ports, r, i, included);
      if (l.pairs.length < 6) l.pairs.push(`${devLabel(r.srcAddr)} → ${devLabel(r.dstAddr)} ${plabel(r)}`);

      const id = s.id + '>' + d.id;
      if (!edges.has(id)) edges.set(id, { id: 'e:' + id, source: s.id, target: d.id, canon, inside, other, ports: new Map(), paths: new Map(), bytes: 0 });
      const e = edges.get(id);
      portEntry(e.ports, r, i, included);
      e.bytes += r.bytes;
      if (r.path) for (const x of [l, e]) x.paths.set(r.path, (x.paths.get(r.path) || 0) + r.bytes);
    });

    // Neighbours left without a connection (all ignored) go away.
    const linked = new Set();
    for (const e of edges.values()) { linked.add(e.source); linked.add(e.target); }
    for (const [id, n] of [...nodes]) if (n.kind === 'neighbour' && !linked.has(id)) nodes.delete(id);

    // Single devices of the same outside network share a dashed box, like
    // groups in the graph.
    const perGroup = new Map();
    for (const n of nodes.values()) {
      if (n.kind === 'neighbour' && n.addr) {
        if (!perGroup.has(n.group)) perGroup.set(n.group, []);
        perGroup.get(n.group).push(n);
      }
    }
    for (const [g, list] of perGroup) {
      if (list.length < 2 || data.groups.get(g).size < 2) continue;
      const box = 'nbox:' + g;
      nodes.set(box, { id: box, label: g, kind: 'nbox', group: g, internal: groupInternal(g) });
      for (const n of list) n.parent = box;
    }
    return { nodes, edges, links, objDevices };
  }

  // pathOf: the way most of a connection's bytes take; '' when unknown.
  const PATHS = { firewall: 'through the firewall', routed: 'routed without a firewall', internet: 'internet', local: 'inside one network' };
  const pathOf = (e) => [...e.paths].sort((a, b) => b[1] - a[1])[0]?.[0] || '';

  // state of a set of ports: all, some or none included
  function portState(ports) {
    const all = [...ports.values()];
    const inc = all.filter((p) => p.included).length;
    return inc === all.length ? 'full' : inc === 0 ? 'none' : 'partial';
  }

  /* ---------- rendering ---------- */

  // What is written below a device's name, on screen and in the exports: its
  // address and the network it is in. Networks and objects stand for many
  // devices and stay as they are.
  const shows = {
    ips: localStorage.getItem('akvarelo:dg-ips') !== 'false',
    nets: localStorage.getItem('akvarelo:dg-nets') !== 'false',
  };
  // netOf is the network to name at a device: none inside that network's box.
  const netOf = (n) => (shows.nets && n.addr && n.group && view.nodes.get(n.parent)?.group !== n.group ? n.group : '');
  const nodeText = (n, net = netOf(n)) =>
    [n.label, shows.ips && n.addr !== n.label && n.addr, net].filter(Boolean).join('\n');

  const css = (n) => getComputedStyle(document.documentElement).getPropertyValue(n).trim();
  let cy = null;
  let view = null;
  let selected = null;

  const lines = (n) => String(n.data('shown') ?? n.data('label')).split('\n');

  function style() {
    return [
      { selector: 'node', style: {
        label: 'data(shown)', 'text-valign': 'center', 'text-halign': 'center', 'font-size': 12,
        color: css('--fg'), shape: 'round-rectangle', 'text-wrap': 'wrap', 'text-max-width': 200,
        width: (n) => Math.min(210, Math.max(64, Math.max(...lines(n).map((l) => l.length)) * 7.2 + 22)),
        height: (n) => 22 + 12 * lines(n).length,
        'background-color': css('--group-fill'), 'border-width': 2, 'border-color': css('--accent'),
      } },
      { selector: 'node[?group][!addr]', style: { 'border-width': 3, 'font-weight': 600 } },
      { selector: 'node.neighbour', style: {
        'background-color': css('--bg-raised'), 'border-style': 'dashed', 'border-color': css('--fg-muted'),
        color: css('--fg-muted'), 'border-width': 1.5,
      } },
      { selector: 'node.neighbour[!internal]', style: { 'border-color': css('--external') } },
      { selector: 'node.member.ext', style: { 'border-color': css('--external') } },
      { selector: 'node[obj]', style: { shape: 'cut-rectangle', 'font-style': 'italic' } },
      { selector: 'node[obj]:parent', style: { shape: 'round-rectangle' } },
      { selector: ':parent', style: {
        'text-valign': 'top', 'text-halign': 'center', 'text-margin-y': -4, padding: 14,
        'background-color': css('--group-fill-open'), 'font-weight': 600,
      } },
      { selector: 'node.nbox', style: {
        'border-style': 'dashed', 'border-width': 1.5, 'border-color': css('--auto'),
        'background-color': css('--bg'), 'background-opacity': 0.6, color: css('--fg-muted'), 'font-size': 11,
      } },
      { selector: 'node.ring', style: {
        shape: 'ellipse', width: 'data(d)', height: 'data(d)', 'background-opacity': 0,
        'border-width': 1, 'border-style': 'dashed', 'border-color': css('--border-strong'),
        label: 'data(label)', 'text-valign': 'top', 'text-halign': 'center', 'text-margin-y': 18,
        'font-size': 11, 'font-weight': 400, color: css('--fg-muted'), events: 'no', 'z-index': 0,
        'z-compound-depth': 'bottom',
      } },
      { selector: 'node.ring.ext', style: { 'border-color': css('--external'), 'border-opacity': 0.5 } },
      { selector: 'edge', style: {
        width: 'data(width)', 'curve-style': 'bezier', 'target-arrow-shape': 'triangle', 'arrow-scale': 0.9,
        'line-color': css('--edge-strong'), 'target-arrow-color': css('--edge-strong'),
        label: 'data(label)', 'font-size': 10, 'text-wrap': 'wrap', color: css('--fg-muted'),
        'text-background-color': css('--bg'), 'text-background-opacity': 0.85, 'text-background-padding': 2,
        'text-rotation': 'autorotate',
      } },
      { selector: 'edge.partial', style: { 'line-color': css('--warn'), 'target-arrow-color': css('--warn') } },
      { selector: 'edge.none', style: {
        'line-style': 'dotted', 'line-color': css('--warn'), 'target-arrow-color': css('--warn'), opacity: 0.7,
      } },
      { selector: 'edge.out', style: {
        'line-style': 'dashed', 'line-color': css('--edge'), 'target-arrow-color': css('--edge'), opacity: 0.7, label: '',
      } },
      // Colour = the way the traffic takes, as in the overview; connections
      // with ports still to pick keep the warning colour.
      ...['firewall', 'routed', 'internet'].map((p) => ({
        selector: `edge.full[path = "${p}"], edge.out[path = "${p}"]`,
        style: { 'line-color': css(`--path-${p}`), 'target-arrow-color': css(`--path-${p}`) },
      })),
      { selector: 'edge.other', style: { 'line-style': 'dotted', opacity: 0.4 } },
      { selector: 'edge.out.hover, edge.out:selected', style: { label: 'data(label)', opacity: 1 } },
      { selector: ':selected', style: { 'overlay-color': css('--accent'), 'overlay-opacity': 0.18, 'overlay-padding': 5 } },
    ];
  }

  function edgeLabel(e) {
    const ports = [...e.ports.values()].sort((a, b) => b.bytes - a.bytes);
    if (!e.inside) return ports.map((p) => p.label).slice(0, 4).join('\n') + (ports.length > 4 ? `\n+${ports.length - 4}` : '');
    const inc = ports.filter((p) => p.included);
    const lines = inc.slice(0, 4).map((p) => p.label + (p.elsewhere.size ? ' ⚠' : ''));
    if (inc.length > 4) lines.push(`+${inc.length - 4}`);
    if (inc.length < ports.length) lines.push(`(${ports.length - inc.length} not included)`);
    return lines.join('\n');
  }

  // setView switches between the overview graph (app.js, left alone while
  // hidden) and the diagram view. The diagram view lies over the graph, so the
  // graph keeps its size and its layout.
  function setView(v) {
    if (v === 'diagram' && !tab()) v = 'overview';
    store.view = v;
    save();
    const dg = v === 'diagram';
    $('dgv').hidden = !dg;
    $('ov-side').hidden = dg;
    $('dg-side').hidden = !dg;
    $('tab-overview').classList.toggle('on', !dg);
    if (window.FilterBuilder) window.FilterBuilder.close();
    if (dg && cy) cy.resize();
    render();
  }

  function render(relayout = false) {
    const t = tab();
    renderTabs();
    if (store.view !== 'diagram') return;
    const empty = !t || t.members.length === 0;
    $('start').hidden = !empty;
    $('tools').hidden = empty;
    if (!cy) initCy();
    if (empty) {
      cy.elements().remove();
      view = null;
      renderSide();
      $('start-input').value = '';
      setTimeout(() => $('start-input').focus(), 0);
      return;
    }

    if (relayout) { t.pos = {}; t.ring = null; }
    view = build(t, $('f-scope').value);
    cy.elements().remove();
    document.querySelector('.dg-help .path-legend').hidden = ![...view.edges.values()].some((e) => e.paths.size);
    const nodes = [...view.nodes.values()].sort((a, b) => (a.parent ? 1 : 0) - (b.parent ? 1 : 0));
    cy.add(nodes.map((n) => ({
      data: { ...n, shown: nodeText(n) },
      classes: n.kind + (n.kind === 'member' && n.internal === false ? ' ext' : ''),
      position: t.pos[n.id] ? { ...t.pos[n.id] } : undefined,
    })));
    cy.add([...view.edges.values()].map((e) => ({
      data: {
        id: e.id, source: e.source, target: e.target, label: edgeLabel(e), path: pathOf(e),
        width: Math.max(1.2, Math.min(6, Math.log10(e.bytes + 1) - 4)),
      },
      classes: e.inside ? 'inside ' + portState(e.ports) : e.other ? 'out other' : 'out',
    })));

    const first = !t.ring;
    layoutInner(t, first);
    layoutRings(t);
    savePositions(t);
    if (first) cy.fit(undefined, 40);
    if (selected && cy.getElementById(selected).length) cy.getElementById(selected).select();
    else selected = null;
    renderSide();
  }

  /* ---------- layout ----------
     Internal members sit in the middle, everything else on two rings:
     internal neighbours, then the internet (members included). Positions
     are kept per tab; only objects without a position get placed, so adding
     or dragging something never moves the rest. */

  const GAP_X = 18; const GAP_Y = 14;
  const rect = (p, w, h) => ({ x1: p.x - w / 2 - GAP_X, x2: p.x + w / 2 + GAP_X, y1: p.y - h / 2 - GAP_Y, y2: p.y + h / 2 + GAP_Y });
  const overlaps = (a, list) => list.some((b) => a.x1 < b.x2 && b.x1 < a.x2 && a.y1 < b.y2 && b.y1 < a.y2);
  const nodeRect = (n) => rect(n.position(), n.width(), n.height());

  const innerNodes = () => cy.nodes('.member').filter((n) => !n.hasClass('ext'));

  function layoutInner(t, first) {
    const inner = innerNodes();
    const top = inner.filter((n) => !n.isChild());
    if (first && (top.length > 1 || inner.some((n) => n.isParent()))) {
      inner.union(inner.edgesWith(inner)).layout({
        name: 'fcose', animate: false, randomize: true, fit: false,
        nodeDimensionsIncludeLabels: true, idealEdgeLength: 180, nodeRepulsion: 15000, quality: 'default',
      }).run();
      return;
    }
    const centre = t.ring ? { x: t.ring.x, y: t.ring.y } : { x: 0, y: 0 };
    const placed = inner.filter((n) => !n.isParent() && t.pos[n.id()]);
    const taken = placed.map(nodeRect);

    // Children of an open network: a grid around where the network was.
    for (const parent of inner.filter((n) => n.isParent())) {
      const kids = parent.children();
      const fresh = kids.filter((k) => !t.pos[k.id()]);
      if (!fresh.length) continue;
      const known = kids.filter((k) => t.pos[k.id()]);
      const base = known.length ? { x: known.min((k) => k.position().x).value, y: known.max((k) => k.position().y).value + 50 }
        : (t.pos[parent.id()] || centre);
      const cols = Math.ceil(Math.sqrt(fresh.length));
      const x0 = known.length ? base.x : base.x - (cols - 1) * 65;
      fresh.forEach((k, i) => {
        k.position({ x: x0 + (i % cols) * 130, y: base.y + Math.floor(i / cols) * 46 });
        taken.push(nodeRect(k));
      });
    }

    // Everything else: the nearest free spot around an inner neighbour.
    for (const n of inner.filter((x) => !x.isParent() && !x.isChild() && !t.pos[x.id()])) {
      const anchor = n.neighborhood('node.member').filter((m) => !m.hasClass('ext') && t.pos[m.id()])[0];
      const from = anchor ? anchor.position() : centre;
      n.position(freeSpot(from, n.width(), n.height(), taken, anchor ? 150 : 0));
      taken.push(nodeRect(n));
    }
  }

  // freeSpot walks outwards in a spiral until a box of w×h fits.
  function freeSpot(from, w, h, taken, startR) {
    for (let r = startR; r < 2000; r += 40) {
      const steps = r === 0 ? 1 : Math.max(8, Math.round((2 * Math.PI * r) / 60));
      for (let i = 0; i < steps; i++) {
        const a = -Math.PI / 2 + (i * 2 * Math.PI) / steps;
        const p = { x: from.x + r * Math.cos(a), y: from.y + r * Math.sin(a) };
        if (!overlaps(rect(p, w, h), taken)) return p;
      }
    }
    return { x: from.x, y: from.y };
  }

  function layoutRings(t) {
    const inner = innerNodes();
    const units = cy.nodes('.neighbour, .nbox, .member.ext').filter((n) => !n.isChild());
    if (!t.ring) {
      const bb = inner.length ? inner.boundingBox() : { x1: 0, x2: 0, y1: 0, y2: 0, w: 0, h: 0 };
      const r1 = Math.max(Math.hypot(bb.w, bb.h) / 2 + 280, 400);
      t.ring = { x: (bb.x1 + bb.x2) / 2, y: (bb.y1 + bb.y2) / 2, r1, r2: r1 + 280 };
    }
    const R = t.ring;
    // Members that wandered close to the ring push both rings outwards.
    const reach = inner.length ? inner.max((n) => Math.hypot(n.position().x - R.x, n.position().y - R.y) + n.width() / 2).value : 0;
    if (reach + 60 > R.r1) {
      const grow = reach + 60 - R.r1;
      for (const u of units) {
        const kids = u.isParent() ? u.children() : u;
        for (const k of kids) {
          const p = k.position();
          const d = Math.hypot(p.x - R.x, p.y - R.y) || 1;
          k.position({ x: p.x + ((p.x - R.x) / d) * grow, y: p.y + ((p.y - R.y) / d) * grow });
        }
      }
      R.r1 += grow; R.r2 += grow;
    }

    const taken = inner.filter((n) => !n.isParent()).map(nodeRect);
    const placedUnit = (u) => (u.isParent() ? u.children().every((k) => t.pos[k.id()]) : !!t.pos[u.id()]);
    for (const u of units.filter(placedUnit)) {
      (u.isParent() ? u.children() : u).forEach((k) => taken.push(nodeRect(k)));
    }

    for (const u of units.filter((x) => !placedUnit(x))) {
      const external = u.data('internal') === false;
      const radius = external ? R.r2 : R.r1;
      const kids = u.isParent() ? u.children() : u;
      const known = u.isParent() ? kids.filter((k) => t.pos[k.id()]) : cy.collection();
      if (known.length) {
        // A new device in a box that is already placed: put it below.
        let y = known.max((k) => k.position().y).value;
        const x = known.min((k) => k.position().x).value;
        kids.filter((k) => !t.pos[k.id()]).forEach((k) => { y += 46; k.position({ x, y }); taken.push(nodeRect(k)); });
        continue;
      }
      const n = kids.length;
      const cols = u.isParent() ? Math.ceil(Math.sqrt(n)) : 1;
      const rows = Math.ceil(n / cols);
      const w = u.isParent() ? cols * 140 : u.width();
      const h = u.isParent() ? rows * 46 + 24 : u.height();

      // Prefer the direction of the members it talks to.
      const peers = kids.neighborhood('node.member');
      let pref = null;
      if (peers.length) {
        const px = peers.reduce((a, p) => a + p.position().x, 0) / peers.length;
        const py = peers.reduce((a, p) => a + p.position().y, 0) / peers.length;
        if (Math.hypot(px - R.x, py - R.y) > 25) pref = Math.atan2(py - R.y, px - R.x);
      }
      if (pref === null) pref = hashAngle(u.id());

      let spot = null;
      for (let rr = radius; !spot && rr < radius + 600; rr += 80) {
        const step = 14 / rr;
        for (let k = 0; k * step < Math.PI; k++) {
          for (const sign of k ? [1, -1] : [1]) {
            const a = pref + sign * k * step;
            const p = { x: R.x + rr * Math.cos(a), y: R.y + rr * Math.sin(a) };
            if (!overlaps(rect(p, w, h), taken)) { spot = p; break; }
          }
          if (spot) break;
        }
      }
      spot ||= { x: R.x + radius * Math.cos(pref), y: R.y + radius * Math.sin(pref) };
      if (u.isParent()) {
        kids.forEach((k, i) => k.position({
          x: spot.x + ((i % cols) - (cols - 1) / 2) * 140,
          y: spot.y + (Math.floor(i / cols) - (rows - 1) / 2) * 46,
        }));
      } else {
        u.position(spot);
      }
      taken.push(rect(spot, w, h));
    }
    drawRings(t, units);
  }

  function hashAngle(id) {
    let h = 0;
    for (const c of id) h = (h * 31 + c.charCodeAt(0)) | 0;
    return ((h >>> 0) % 360) * Math.PI / 180;
  }

  function drawRings(t, units) {
    cy.remove('node.ring');
    const R = t.ring;
    const hasInt = units.some((u) => u.data('internal') !== false);
    const hasExt = units.some((u) => u.data('internal') === false);
    const add = (id, r, label, cls) => {
      const n = cy.add({ data: { id, d: r * 2, label }, classes: 'ring' + cls, position: { x: R.x, y: R.y } });
      n.unselectify(); n.ungrabify();
    };
    if (hasInt) add('ring:int', R.r1, 'internal', '');
    if (hasExt) add('ring:ext', R.r2, 'internet', ' ext');
  }

  function savePositions(t) {
    cy.nodes().not('.ring').forEach((n) => { t.pos[n.id()] = { ...n.position() }; });
    save();
  }

  function initCy() {
    cy = cytoscape({ container: $('dg-cy'), minZoom: 0.08, maxZoom: 3, style: style(), wheelSensitivity: 0.3 });
    cy.on('tap', (ev) => {
      selected = ev.target === cy || ev.target.hasClass('ring') ? null : ev.target.id();
      renderSide();
    });
    cy.on('dbltap', 'node', (ev) => {
      const d = ev.target.data();
      if (d.kind === 'neighbour') addMember(keyOf(d));
      else if (d.kind === 'nbox') { tab().override[d.group] = 'group'; save(); render(); }
      else if (d.obj) toggleOpen('obj:' + d.obj);
      else if (d.group && !d.addr) toggleOpen(d.group);
      else if (d.inGroup) toggleOpen(d.openKey);
    });
    cy.on('dbltap', 'edge.out', (ev) => {
      const n = [ev.target.source(), ev.target.target()].find((x) => x.data('kind') === 'neighbour');
      if (n) addMember(keyOf(n.data()));
    });
    cy.on('mouseover', 'edge.out', (ev) => ev.target.addClass('hover'));
    cy.on('mouseout', 'edge.out', (ev) => ev.target.removeClass('hover'));
    cy.on('mouseover', 'node.neighbour', (ev) => ev.target.connectedEdges().addClass('hover'));
    cy.on('mouseout', 'node.neighbour', (ev) => ev.target.connectedEdges().removeClass('hover'));
    // Dragging moves only what was dragged; the new spot is remembered.
    cy.on('dragfree', 'node', () => savePositions(tab()));
    cy.on('cxttap', (ev) => {
      const m = window.akvMenu;
      if (!m || (ev.target !== cy && ev.target.hasClass('ring'))) return;
      const x = ev.originalEvent ? ev.originalEvent.clientX : 0;
      const y = ev.originalEvent ? ev.originalEvent.clientY : 0;
      if (ev.target === cy) { m.open(x, y, 'Diagram', backgroundMenu(m)); return; }
      selected = ev.target.id();
      cy.elements().unselect();
      ev.target.select();
      renderSide();
      if (ev.target.isNode()) m.open(x, y, ev.target.data('label'), nodeMenu(ev.target.data(), m));
      else m.open(x, y, 'Connection', edgeMenu(ev.target, m));
    });
    $('dg-cy').addEventListener('contextmenu', (ev) => ev.preventDefault());
  }

  /* ---------- context menu ----------
     The diagram actions of the side panel, plus the overview's focus: show a
     device or network in the graph, filtered like there. */

  // inOverview switches to the graph and focuses it on q.
  const inOverview = (m, q, dir) => () => { setView('overview'); m.focus({ q, dir }); };

  function focusItems(m, q, what) {
    return [
      { label: `Only this ${what} in the overview`, run: inOverview(m, q, 'any') },
      { label: 'Only as source', run: inOverview(m, q, 'src') },
      { label: 'Only as destination', run: inOverview(m, q, 'dst') },
    ];
  }

  function nodeMenu(d, m) {
    const act = (label, a) => ({ label, run: () => runAct(a) });
    const items = [];
    if (d.kind === 'nbox') {
      return [act('Merge into one box', 'merge'), act('Ignore all of them', 'ignore-box'), m.SEP,
        ...focusItems(m, d.group, 'network')];
    }
    if (d.kind === 'neighbour') {
      items.push(act('Add with all ports', 'add'), act('Ignore', 'ignore-node'));
      if (d.obj) items.push(act('Edit object', 'edit-obj'));
      else if (d.group && !d.addr) items.push(act('Show single devices', 'split'));
      else if (data.groups.get(d.group)?.size > 1) items.push(act('Merge network ' + d.group, 'merge'));
    } else {
      if (d.obj) items.push(act(d.open ? 'Close object' : 'Open object', 'toggle'), act('Edit object', 'edit-obj'));
      else if (d.group && !d.addr) items.push(act(d.open ? 'Close network' : 'Open network', 'toggle'));
      if (d.inGroup) {
        items.push(act(`Take out of ${d.openKey.startsWith('obj:') ? 'object' : 'network'}`, 'pull'));
        items.push({ label: d.openKey.startsWith('obj:') ? 'Close object' : 'Close network', run: () => toggleOpen(d.openKey) });
      } else {
        items.push(act('Remove from diagram', 'remove'));
      }
    }
    if (d.addr) {
      items.push(m.SEP, ...focusItems(m, d.addr, 'device'));
      if (d.group) items.push({ label: 'Only subnet ' + d.group, run: inOverview(m, d.group, 'any') });
      items.push(m.SEP, { label: 'Copy IP address', run: () => m.copy(d.addr) });
    } else if (d.group) {
      items.push(m.SEP, ...focusItems(m, d.group, 'network'), m.SEP, { label: 'Copy name', run: () => m.copy(d.group) });
    } else {
      items.push(m.SEP, { label: 'Copy name', run: () => m.copy(d.label) });
    }
    return items;
  }

  function edgeMenu(e, m) {
    const v = view.edges.get(e.id().slice(2));
    const end = (n) => n.data('addr') || (n.data('obj') ? null : n.data('group'));
    const items = [];
    if (!v.inside) items.push({ label: 'Add with all ports', run: () => {
      const n = [e.source(), e.target()].find((x) => x.data('kind') === 'neighbour');
      if (n) addMember(keyOf(n.data()));
    } });
    items.push({ label: 'Ignore this connection', run: () => runAct('ignore-link') });
    const src = end(e.source()); const dst = end(e.target());
    if (src || dst) items.push(m.SEP);
    if (src) items.push({ label: `Only ${e.source().data('label')} as source in the overview`, run: inOverview(m, src, 'src') });
    if (dst) items.push({ label: `Only ${e.target().data('label')} as destination in the overview`, run: inOverview(m, dst, 'dst') });
    return items;
  }

  // expandAll opens every network and object of the diagram and shows the
  // single devices of every neighbour network; collapseAll closes them and
  // merges every neighbour network into one box. Like Expand all / Collapse
  // all in the overview.
  function expandAll() {
    const t = tab();
    if (!t || !view) return;
    t.open = t.members.filter((k) => k.startsWith('obj:')).concat(t.members.filter((k) => k.startsWith('grp:')).map((k) => k.slice(4)));
    for (const n of view.nodes.values()) {
      if (n.kind === 'neighbour' && n.group && !n.addr && !n.obj) t.override[n.group] = 'devices';
    }
    save(); render();
  }
  function collapseAll() {
    const t = tab();
    if (!t || !view) return;
    t.open = [];
    for (const n of view.nodes.values()) {
      if (n.kind === 'nbox' || (n.kind === 'neighbour' && n.addr && data.groups.get(n.group)?.size > 1)) t.override[n.group] = 'group';
    }
    save(); render();
  }

  function backgroundMenu(m) {
    return [
      { label: 'Expand all', run: expandAll },
      { label: 'Collapse all', run: collapseAll },
      m.SEP,
      { label: 'Fit', run: () => cy.fit(undefined, 40) },
      { label: 'Re-layout', run: () => render(true) },
    ];
  }

  const keyOf = (d) => (d.obj ? 'obj:' + d.obj : d.addr ? 'dev:' + d.addr : 'grp:' + d.group);

  function renderTabs() {
    $('tabs').innerHTML = store.tabs.map((t) => `
      <span class="dg-tab ${t.id === store.active && store.view === 'diagram' ? 'on' : ''}" data-id="${t.id}" title="Double-click to rename">
        ${esc(t.name)} <span class="x" data-close="${t.id}" title="Delete">×</span></span>`).join('');
    $('start-title').textContent = tab() ? `${tab().name}: start with one object` : 'Start with one object';
  }

  const nodeLabel = (id) => (view.nodes.get(id) || {}).label || id.slice(4);

  const HIGH_HINT = `<p class="muted">high: no end is on a known port.
    <a href="inventory.html#services">Name the service</a></p>`;

  // portForm lists the ports of a canonical link with checkboxes.
  function portForm(link) {
    const ports = [...link.ports.values()].sort((a, b) => b.bytes - a.bytes);
    return `<div class="ports-form">${ports.map((p) => {
      const checked = link.inside ? p.included : !p.elsewhere.size;
      const warn = p.elsewhere.size ? `<span class="warn" title="already documented there">⚠ in ${esc([...p.elsewhere].join(', '))}</span>` : '';
      return `<label><input type="checkbox" data-pid="${esc(p.id)}" ${checked ? 'checked' : ''}>
        <span>${esc(p.label)} <span class="muted">${bytes(p.bytes)}</span> ${warn}</span></label>`;
    }).join('')}</div>${ports.some((p) => !p.port && /\/high$/i.test(p.label)) ? HIGH_HINT : ''}`;
  }

  function renderSide() {
    const sel = $('sel');
    const el = selected && cy ? cy.getElementById(selected) : null;
    if (!el || !el.length) {
      sel.innerHTML = '<h3>Selection</h3><p class="muted">Click a box or an arrow.</p>';
    } else if (el.isNode()) {
      const d = el.data();
      const isGroup = d.group && !d.addr;
      const acts = [];
      if (d.kind === 'neighbour') {
        acts.push('<button data-act="add">Add with all ports</button>');
        acts.push('<button data-act="ignore-node">Ignore</button>');
        if (d.obj) acts.push('<button data-act="edit-obj">Edit object</button>');
        else if (isGroup) acts.push('<button data-act="split">Show single devices</button>');
        else if (data.groups.get(d.group)?.size > 1) acts.push(`<button data-act="merge">Merge network ${esc(d.group)}</button>`);
      } else if (d.kind === 'nbox') {
        acts.push('<button data-act="merge">Merge into one box</button>');
        acts.push('<button data-act="ignore-box">Ignore all of them</button>');
      } else {
        if (d.obj) acts.push(`<button data-act="toggle">${d.open ? 'Close' : 'Open'} object</button>`);
        if (d.obj) acts.push('<button data-act="edit-obj">Edit object</button>');
        if (isGroup) acts.push(`<button data-act="toggle">${d.open ? 'Close' : 'Open'} network</button>`);
        if (!d.inGroup) acts.push('<button data-act="remove">Remove</button>');
        if (d.inGroup) acts.push(`<button data-act="pull">Take out of ${d.openKey.startsWith('obj:') ? 'object' : 'network'}</button>`);
      }
      const items = el.connectedEdges().map((e) => {
        const v = view.edges.get(e.id().slice(2));
        const other = e.source().id() === el.id() ? '→ ' + e.target().data('label') : '← ' + e.source().data('label');
        const st = v.inside ? portState(v.ports) : 'out';
        return `<li class="st-${st}">${esc(other)} <span class="muted">${portSummary([...v.ports.values()])}</span></li>`;
      }).join('');
      const dev = d.addr ? data.devices.get(d.addr) : null;
      const o = d.obj ? objById(d.obj) : null;
      const info = o ? `custom object · ${o.match.join(', ')}${o.ports.length ? ' · ports ' + o.ports.join(', ') : ''}`
        : dev ? dev.addr + ' · ' + dev.group : `network · ${data.groups.get(d.group)?.size || 0} devices`;
      sel.innerHTML = `<h3>${d.kind === 'member' ? 'In diagram' : 'Neighbour'}</h3>
        <h4>${esc(d.label)}</h4>
        <p class="muted">${esc(info)}</p>
        <div class="acts">${acts.join('')}</div>
        <ul>${items || '<li class="muted">no connections</li>'}</ul>
        ${o ? objectInspect(o, el.id()) : ''}`;
    } else {
      const v = view.edges.get(selected.slice(2));
      const link = view.links.get(v.canon);
      const st = link.inside ? portState(link.ports) : 'out';
      const note = { full: 'All ports included.', partial: 'Some ports are not included.', none: 'No port included yet.', out: 'Pick the ports that belong in this diagram.' }[st];
      sel.innerHTML = `<h3>${link.inside ? 'Connection' : 'Neighbour connection'}</h3>
        <h4>${esc(nodeLabel(link.source))} → ${esc(nodeLabel(link.target))}</h4>
        ${pathOf(link) ? `<p class="muted">${[...link.paths].sort((a, b) => b[1] - a[1]).map(([p, b]) => `<i class="sw path ${esc(p)}"></i> ${esc(PATHS[p] || p)}, ${bytes(b)}`).join('<br>')}</p>` : ''}
        <p class="muted st-${st}">${note}</p>
        ${portForm(link)}
        <div class="acts">
          <button data-act="${link.inside ? 'save-ports' : 'add-ports'}" class="primary">${link.inside ? 'Save ports' : 'Add with selected ports'}</button>
          <button data-act="all">all</button><button data-act="none">none</button>
          <button data-act="ignore-link" title="Hide this connection in this diagram">Ignore</button>
        </div>
        <p class="muted">e.g. ${link.pairs.map(esc).join('<br>')}</p>`;
    }

    const inside = view ? [...view.links.values()].filter((l) => l.inside) : [];
    const icon = { full: '●', partial: '◐', none: '○' };
    $('conn-count').textContent = inside.length || '';
    $('conns').innerHTML = inside.map((l) => {
      const st = portState(l.ports);
      const inc = [...l.ports.values()].filter((p) => p.included);
      const warn = inc.some((p) => p.elsewhere.size) ? ' <span class="warn">⚠</span>' : '';
      return `<div class="conn st-${st}" data-canon="${esc(l.canon)}">
        <span class="ic">${icon[st]}</span> ${esc(nodeLabel(l.source))} → ${esc(nodeLabel(l.target))}${warn}
        <div class="ports">${portSummary(inc) || 'no ports'}${st === 'partial' ? ` · ${l.ports.size - inc.length} not included` : ''}</div></div>`;
    }).join('') || '<p class="muted">Nothing yet. Double-click a dashed neighbour.</p>';

    const t = tab();
    const ign = t ? [...t.ignored.nodes.map((k) => ({ kind: 'node', key: k, label: keyLabel(k) })),
      ...t.ignored.links.map((k) => ({ kind: 'link', key: k, label: k.split('>').map(keyLabel).join(' → ') }))] : [];
    $('ignored-sec').hidden = !ign.length;
    $('ign-count').textContent = ign.length;
    $('ignored').innerHTML = ign.map((x) => `<div class="ign-row" data-unignore="${esc(x.kind)}|${esc(x.key)}" title="Click to show again">
      <span class="muted">${esc(x.label)}</span><span class="undo">↺ show</span></div>`).join('');
  }

  // objectInspect lists the devices an object swallowed in this diagram, and
  // warns when an internet object also caught internal addresses.
  function objectInspect(o, id) {
    const devs = [...(view.objDevices.get(id) || new Map()).values()].sort((a, b) => b.bytes - a.bytes);
    const internal = devs.filter((x) => data.devices.get(x.addr)?.internal);
    const warn = !objInternal(o) && internal.length
      ? `<p class="warn">⚠ ${internal.length} internal device(s) matched too, e.g. ${esc(internal.slice(0, 3).map((x) => devLabel(x.addr)).join(', '))}.
         A prefix like <code>0.0.0.0/0</code> covers private space; use <code>external</code> alone.</p>` : '';
    const rows = devs.slice(0, 40).map((x) => {
      const dev = data.devices.get(x.addr);
      return `<li>${esc(devLabel(x.addr))} <span class="muted">${esc(dev?.name ? x.addr : dev?.group || '')}
        · ${esc([...x.ports].join(', '))} · ${bytes(x.bytes)}</span>${dev?.internal ? ' <span class="warn">internal</span>' : ''}</li>`;
    }).join('');
    return `<h3 class="obj-h">Matched here <span class="muted">${devs.length} devices</span></h3>${warn}
      <ul class="obj-devs">${rows || '<li class="muted">nothing in this diagram</li>'}${devs.length > 40 ? `<li class="muted">… ${devs.length - 40} more</li>` : ''}</ul>`;
  }

  // keyLabel names a node key even when it is not drawn right now.
  function keyLabel(k) {
    const v = k.slice(4);
    if (k.startsWith('dev:')) return devLabel(v);
    if (k.startsWith('obj:')) return objById(v)?.name || '(deleted object)';
    return v;
  }

  /* ---------- actions ---------- */

  // addMember puts a key into the diagram. With ports, exactly those ports
  // of that one link are included; without, every port to existing members.
  function addMember(key, only) {
    const t = tab();
    if (!key) return;
    if (!t.members.includes(key)) {
      t.members.push(key);
      // An internal neighbour moves from the ring into the middle; internet
      // objects keep their place on the outer ring.
      if (isInternalKey(key)) delete t.pos[key];
    }
    if (only) {
      if (only.pids.length) t.ports[only.canon] = only.pids;
    } else {
      const v = build(t, false);
      for (const l of v.links.values()) {
        if (!l.inside || t.ports[l.canon]) continue;
        if (l.source === key || l.target === key) t.ports[l.canon] = [...l.ports.keys()];
      }
    }
    save();
    selected = key;
    render();
  }

  function isInternalKey(key) {
    if (key.startsWith('obj:')) { const o = objById(key.slice(4)); return o ? objInternal(o) : true; }
    if (key.startsWith('dev:')) return data.devices.get(key.slice(4))?.internal !== false;
    return [...(data.groups.get(key.slice(4)) || [])].some((a) => data.devices.get(a).internal);
  }

  function removeMember(key) {
    const t = tab();
    if (isInternalKey(key)) delete t.pos[key]; // back out onto the ring
    t.members = t.members.filter((k) => k !== key);
    t.open = t.open.filter((g) => g !== key && 'grp:' + g !== key);
    for (const c of Object.keys(t.ports)) {
      const [s, d] = c.split('>');
      if (s === key || d === key) delete t.ports[c];
    }
    save();
    selected = null;
    render();
  }

  // toggleOpen opens or closes a network (by name) or an object ('obj:<id>').
  function toggleOpen(k) {
    const t = tab();
    t.open = t.open.includes(k) ? t.open.filter((g) => g !== k) : [...t.open, k];
    save();
    render();
  }

  function checkedPids() {
    return [...$('sel').querySelectorAll('input[data-pid]:checked')].map((b) => b.dataset.pid);
  }

  function onSideClick(ev) {
    const un = ev.target.closest('[data-unignore]');
    if (un) {
      const t = tab();
      const [kind, ...rest] = un.dataset.unignore.split('|');
      const key = rest.join('|');
      if (kind === 'node') t.ignored.nodes = t.ignored.nodes.filter((k) => k !== key);
      else t.ignored.links = t.ignored.links.filter((k) => k !== key);
      save(); render();
      return;
    }
    const conn = ev.target.closest('[data-canon]');
    if (conn) {
      const e = [...view.edges.values()].find((x) => x.canon === conn.dataset.canon);
      if (!e) return;
      selected = e.id;
      cy.elements().unselect();
      cy.getElementById(selected).select();
      renderSide();
      return;
    }
    const b = ev.target.closest('button[data-act]');
    if (b) runAct(b.dataset.act);
  }

  // runAct runs an action of the side panel or the context menu on the
  // selected element.
  function runAct(act) {
    const t = tab();
    const el = cy.getElementById(selected);
    const d = el.data();
    const link = el.isEdge && el.isEdge() ? view.links.get(view.edges.get(selected.slice(2)).canon) : null;
    switch (act) {
      case 'add': addMember(keyOf(d)); break;
      case 'add-ports': {
        const pids = checkedPids();
        if (!pids.length) { toast('Pick at least one port.'); return; }
        const n = view.nodes.get(link.source)?.kind === 'neighbour' ? view.nodes.get(link.source) : view.nodes.get(link.target);
        addMember(keyOf(n), { canon: link.canon, pids });
        selected = view.edges.has(link.canon) ? 'e:' + link.canon : null;
        renderSide();
        break;
      }
      case 'save-ports': {
        const pids = checkedPids();
        if (pids.length) t.ports[link.canon] = pids; else delete t.ports[link.canon];
        save(); render();
        break;
      }
      case 'all': case 'none':
        $('sel').querySelectorAll('input[data-pid]').forEach((x) => { x.checked = act === 'all'; });
        break;
      case 'split': t.override[d.group] = 'devices'; save(); selected = null; render(); break;
      case 'merge': t.override[d.group] = 'group'; save(); selected = 'grp:' + d.group; render(); break;
      case 'toggle': toggleOpen(d.obj ? 'obj:' + d.obj : d.group); break;
      case 'pull': t.members.push('dev:' + d.addr); save(); render(); break;
      case 'remove': removeMember(selected); break;
      case 'ignore-node':
        t.ignored.nodes.push(selected); save(); selected = null; render(); break;
      case 'ignore-box':
        for (const k of el.children()) t.ignored.nodes.push(k.id());
        save(); selected = null; render(); break;
      case 'ignore-link':
        t.ignored.links.push(link.canon); save(); selected = null; render(); break;
      case 'edit-obj': openObjects(d.obj); break;
    }
  }

  // Exports hold what was put into the diagram: its members and the ports
  // picked for them. Neighbours are only there to choose from.
  const pickedPorts = (e) => [...e.ports.values()].filter((p) => p.included);
  const exportedEdges = () => [...view.edges.values()].filter((e) => e.inside && pickedPorts(e).length);
  const exportLabel = (e) => pickedPorts(e).map((p) => p.label).join('\n');

  function mermaid() {
    const ids = new Map();
    const id = (k) => { if (!ids.has(k)) ids.set(k, 'n' + ids.size); return ids.get(k); };
    const q = (s) => String(s).replace(/"/g, '#quot;');
    const out = [`---\ntitle: ${q(tab().name)}\n---`, 'flowchart LR'];
    const nodes = [...view.nodes.values()].filter((x) => x.kind === 'member');
    const box = (n, pad, net) => out.push(`${pad}${id(n.id)}["${q(nodeText(n, net)).replace(/\n/g, '<br>')}"]`);
    const frame = (key, label, inner) => {
      out.push(`  subgraph ${id(key)}["${q(label)}"]`);
      for (const x of inner) box(x, '    ', x.parent ? netOf(x) : '');
      out.push('  end');
    };
    // A network is a frame around its devices, together with those of the
    // same network that were added one by one.
    const single = new Map(); // network -> devices without a box
    for (const n of nodes) if (!n.parent && netOf(n)) single.set(n.group, [...(single.get(n.group) || []), n]);
    for (const n of nodes) {
      if (n.parent) continue;
      const inner = nodes.filter((x) => x.parent === n.id);
      const net = n.addr ? netOf(n) : inner.length && !n.obj ? n.group : '';
      const more = single.get(net) || [];
      if (net && !n.addr) { frame(n.id, n.label, [...inner, ...more]); single.delete(net); }
      else if (inner.length) frame(n.id, n.label, inner);
      else if (!net) box(n, '  ');
    }
    for (const [net, list] of single) frame('net:' + net, net, list);
    for (const e of exportedEdges()) {
      out.push(`  ${id(e.source)} -->|"${q(exportLabel(e).replace(/\n/g, '<br>'))}"| ${id(e.target)}`);
    }
    return out.join('\n');
  }

  // loadMermaid fetches the renderer (2.7 MB) when a preview first needs it.
  let mermaidLib = null;
  function loadMermaid() {
    mermaidLib ||= new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = 'vendor/mermaid.min.js';
      s.onload = () => resolve(window.mermaid);
      s.onerror = () => { mermaidLib = null; reject(new Error('renderer not loaded')); };
      document.head.appendChild(s);
    });
    return mermaidLib;
  }

  // previewMermaid shows the diagram as Mermaid draws it, next to its text.
  async function previewMermaid() {
    if (!tab() || !view) return;
    const text = mermaid();
    $('mm-title').textContent = tab().name;
    $('mm-text').value = text;
    $('mm-note').hidden = exportedEdges().length > 0;
    $('mm-out').textContent = 'Drawing …';
    if (!$('mm').open) $('mm').showModal();
    try {
      const lib = await loadMermaid();
      // strict: device names come from DNS and must not turn into HTML
      lib.initialize({ startOnLoad: false, securityLevel: 'strict', theme: document.documentElement.dataset.theme === 'light' ||
        (!document.documentElement.dataset.theme && matchMedia('(prefers-color-scheme: light)').matches) ? 'default' : 'dark' });
      const { svg } = await lib.render('mm-svg', text);
      $('mm-out').innerHTML = svg;
    } catch (err) {
      $('mm-out').textContent = 'No preview: ' + err.message;
    }
  }

  async function copyMermaid() {
    try { await navigator.clipboard.writeText($('mm-text').value); $('mm').close(); toast('Mermaid copied to the clipboard'); }
    catch (_) { $('mm-text').select(); } // no clipboard access: ready for Ctrl+C
  }

  // exportExcalidraw writes an .excalidraw file, at the positions on screen.
  // Excalidraw fills in the element fields left out here when it loads it.
  function exportExcalidraw() {
    const t = tab();
    if (!t || !view) return;
    const els = [];
    let n = 0;
    const seed = () => Math.floor(Math.random() * 2 ** 31);
    const base = (type, x, y, w, h, extra) => ({
      id: `${type[0]}${n++}`, type, x, y, width: w, height: h, angle: 0,
      strokeColor: '#1e1e1e', backgroundColor: 'transparent', fillStyle: 'solid',
      strokeWidth: 1, strokeStyle: 'solid', roughness: 0, opacity: 100,
      groupIds: [], frameId: null, roundness: null, seed: seed(), version: 1, versionNonce: seed(),
      isDeleted: false, boundElements: [], updated: Date.now(), link: null, locked: false, ...extra,
    });
    const text = (str, x, y, w, h, extra) => base('text', x, y, w, h, {
      text: str, originalText: str, fontSize: 14, fontFamily: 2, textAlign: 'center',
      verticalAlign: 'middle', containerId: null, lineHeight: 1.25, autoResize: true, ...extra,
    });
    const box = new Map(); // cy node id -> excalidraw element
    const nodes = cy.nodes().filter((x) => x.data('kind') === 'member');
    // parents first, so children sit on top
    for (const x of nodes.sort((a, b) => (a.isParent() ? 0 : 1) - (b.isParent() ? 0 : 1))) {
      const bb = x.boundingBox({ includeLabels: false });
      const ext = x.hasClass('ext') || x.data('internal') === false;
      const r = base('rectangle', bb.x1, bb.y1, bb.w, bb.h, {
        roundness: { type: 3 },
        backgroundColor: x.isParent() ? 'transparent' : ext ? '#fcc2d7' : '#a5d8ff',
        strokeStyle: x.isParent() ? 'dashed' : 'solid',
        strokeColor: ext ? '#c2255c' : '#1971c2',
      });
      els.push(r);
      box.set(x.id(), r);
      const label = String(x.data('shown'));
      if (x.isParent()) {
        els.push(text(label, bb.x1 + 8, bb.y1 + 4, label.length * 8, 18, { textAlign: 'left', verticalAlign: 'top' }));
      } else {
        const tx = text(label, bb.x1, bb.y1, bb.w, bb.h, { containerId: r.id });
        r.boundElements.push({ type: 'text', id: tx.id });
        els.push(tx);
      }
    }
    const pathColor = { firewall: '#e8590c', routed: '#868e96', internet: '#1971c2' };
    for (const e of exportedEdges()) {
      const s = box.get(e.source); const d = box.get(e.target);
      if (!s || !d) continue;
      const sx = s.x + s.width / 2; const sy = s.y + s.height / 2;
      const dx = d.x + d.width / 2; const dy = d.y + d.height / 2;
      const a = base('arrow', sx, sy, dx - sx, dy - sy, {
        points: [[0, 0], [dx - sx, dy - sy]], lastCommittedPoint: null,
        startArrowhead: null, endArrowhead: 'arrow', roundness: { type: 2 },
        strokeColor: pathColor[pathOf(e)] || '#495057', strokeWidth: 1.5,
        startBinding: { elementId: s.id, focus: 0, gap: 4 }, endBinding: { elementId: d.id, focus: 0, gap: 4 },
      });
      s.boundElements.push({ type: 'arrow', id: a.id });
      d.boundElements.push({ type: 'arrow', id: a.id });
      els.push(a);
      const label = exportLabel(e);
      const tx = text(label, (sx + dx) / 2 - 60, (sy + dy) / 2 - 10, 120, 14 * label.split('\n').length, { fontSize: 11, containerId: a.id });
      a.boundElements.push({ type: 'text', id: tx.id });
      els.push(tx);
    }
    const file = { type: 'excalidraw', version: 2, source: 'akvarelo', elements: els,
      appState: { viewBackgroundColor: '#ffffff', gridSize: null }, files: {} };
    const blob = new Blob([JSON.stringify(file, null, 1)], { type: 'application/json' });
    const link = document.createElement('a');
    link.href = URL.createObjectURL(blob);
    link.download = t.name.replace(/[^\w.-]+/g, '_') + '.excalidraw';
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
    toast(`Saved ${link.download}: open it on excalidraw.com or in the VS Code extension`);
    return file;
  }

  /* ---------- custom objects panel ---------- */

  const splitList = (v) => v.split(',').map((x) => x.trim()).filter(Boolean);

  // matchCount: how many known devices the match list catches (ports aside).
  function matchCount(o) {
    let i = 0; let e = 0;
    for (const d of data.devices.values()) {
      if (o.match.some((m) => tokenMatches(m, d))) { if (d.internal) i++; else e++; }
    }
    // internal matches only deserve a warning on an internet object
    const int = !i ? '' : objInternal(o) ? `${i} int` : `<span class="warn" title="an internet object that also swallows internal devices">${i} int</span>`;
    return [e ? `${e} ext` : '', int].filter(Boolean).join(' + ') || '0 devices';
  }

  function renderObjectList(currentId) {
    $('o-all').checked = objsOn;
    $('obj-list').closest('.dg-objs').classList.toggle('all-off', !objsOn);
    $('obj-list').innerHTML = objects.map((o) => `
      <div class="obj-row ${o.id === currentId ? 'on' : ''} ${o.off ? 'off' : ''}" data-obj="${esc(o.id)}"
           title="${esc(o.match.join(', '))}${o.ports.length ? ' · ports ' + esc(o.ports.join(', ')) : ''}">
        <input type="checkbox" data-toggle="${esc(o.id)}" ${o.off ? '' : 'checked'} title="Use this object">
        <b>${esc(o.name)}</b><span class="sub">${esc(o.match.join(', '))}${o.ports.length ? ' · ' + esc(o.ports.join(', ')) : ''}</span>
        <span class="cnt">${matchCount(o)}</span></div>`).join('')
      || '<p class="muted">No objects yet. An object groups devices, e.g. all internet clients on 443.</p>';
  }

  function openObjects(id) {
    const o = id ? objById(id) : null;
    $('o-id').value = o ? o.id : '';
    $('o-name').value = o ? o.name : '';
    $('o-match').value = o ? o.match.join(', ') : '';
    $('o-ports').value = o ? o.ports.join(', ') : '';
    $('o-delete').hidden = !o;
    $('obj-err').hidden = true;
    renderObjectList(o && o.id);
    $('objects-panel').hidden = false;
    setTimeout(() => $('o-name').focus(), 0);
  }
  function closeObjects() { $('objects-panel').hidden = true; renderObjectList(null); }

  function bindObjects() {
    $('o-all').addEventListener('change', () => {
      objsOn = $('o-all').checked;
      localStorage.setItem('akvarelo:dg-objects-on', String(objsOn));
      renderObjectList($('objects-panel').hidden ? null : $('o-id').value);
      render();
    });
    $('obj-list').addEventListener('change', (ev) => {
      const o = objById(ev.target.dataset.toggle);
      if (!o) return;
      o.off = !ev.target.checked;
      saveObjects();
      renderObjectList($('objects-panel').hidden ? null : $('o-id').value);
      render();
    });
    $('obj-list').addEventListener('click', (ev) => {
      if (ev.target.dataset.toggle) return;
      const row = ev.target.closest('[data-obj]');
      if (!row) return;
      if (!$('objects-panel').hidden && $('o-id').value === row.dataset.obj) closeObjects();
      else openObjects(row.dataset.obj);
    });
    $('o-new').addEventListener('click', () => openObjects(null));
    $('o-cancel').addEventListener('click', closeObjects);
    $('objects-panel').addEventListener('submit', (ev) => {
      ev.preventDefault();
      const name = $('o-name').value.trim();
      const match = splitList($('o-match').value);
      const ports = splitList($('o-ports').value);
      const fail = (m) => { $('obj-err').textContent = m; $('obj-err').hidden = false; };
      if (!name || !match.length) return fail('An object needs a name and at least one match.');
      const id = $('o-id').value;
      if (objects.some((o) => lc(o.name) === lc(name) && o.id !== id)) return fail(`"${name}" exists already.`);
      if (id) Object.assign(objById(id), { name, match, ports });
      else objects.push({ id: 'o' + Date.now().toString(36), name, match, ports });
      saveObjects();
      fillObjectList();
      openObjects(id || objects[objects.length - 1].id);
      toast(`Saved ${name}`);
      render();
    });
    $('o-delete').addEventListener('click', () => {
      const id = $('o-id').value;
      const o = objById(id);
      if (!o || !confirm(`Delete object "${o.name}"? Diagrams that hold it lose it.`)) return;
      objects.splice(objects.indexOf(o), 1);
      for (const t of store.tabs) {
        t.members = t.members.filter((k) => k !== 'obj:' + id);
        t.ignored.nodes = t.ignored.nodes.filter((k) => k !== 'obj:' + id);
        for (const c of Object.keys(t.ports)) if (c.includes('obj:' + id)) delete t.ports[c];
      }
      saveObjects(); save(); fillObjectList(); openObjects(null); render();
    });
  }

  /* ---------- wiring ---------- */

  function bind() {
    $('dg-window').value = win;
    $('dg-window').addEventListener('change', async () => {
      win = $('dg-window').value;
      localStorage.setItem('akvarelo:dg-window', win);
      await loadFlows();
      render();
    });
    $('btn-new').addEventListener('click', () => {
      const name = prompt('Name of the diagram', `Diagram ${store.tabs.length + 1}`);
      if (!name) return;
      newTab(name.trim());
      selected = null;
      if (cy) cy.elements().remove();
      setView('diagram');
    });
    $('tabs').addEventListener('click', (ev) => {
      const x = ev.target.closest('[data-close]');
      if (x) {
        const t = store.tabs.find((y) => y.id === x.dataset.close);
        if (!confirm(`Delete diagram "${t.name}"?`)) return;
        store.tabs = store.tabs.filter((y) => y !== t);
        if (store.active === t.id) store.active = store.tabs[0]?.id || null;
        save(); selected = null; if (cy) cy.elements().remove();
        setView(store.tabs.length && store.view === 'diagram' ? 'diagram' : 'overview');
        return;
      }
      const el = ev.target.closest('[data-id]');
      if (!el) return;
      if (el.dataset.id !== store.active) {
        store.active = el.dataset.id;
        selected = null; if (cy) cy.elements().remove();
      }
      if (store.view !== 'diagram' || !cy) setView('diagram');
      else { save(); render(); }
    });
    $('tab-overview').addEventListener('click', () => setView('overview'));
    $('btn-excalidraw').addEventListener('click', exportExcalidraw);
    // The files come from the server, so send pending changes first.
    const download = (url) => { flush(); setTimeout(() => { location.href = url; }, 300); };
    $('btn-export').addEventListener('click', () => { if (tab()) download('api/diagrams/' + encodeURIComponent(tab().id) + '/export'); });
    $('btn-export-all').addEventListener('click', () => download('api/diagrams/export'));
    $('btn-import').addEventListener('click', () => $('import-file').click());
    $('import-file').addEventListener('change', async (ev) => {
      const file = ev.target.files[0];
      ev.target.value = '';
      if (!file) return;
      try {
        const res = await api('POST', 'api/diagrams/import', JSON.parse(await file.text()));
        const [list, objs] = await Promise.all([api('GET', 'api/diagrams?full=1'), api('GET', 'api/objects')]);
        objects.splice(0, objects.length, ...objs);
        const added = list.filter((x) => res.ids.includes(x.id)).map((x) => norm(x.data));
        if (!added.length) { toast('The file holds no diagram.'); return; }
        for (const t of added) saved.set(t.id, JSON.stringify(t));
        store.tabs.push(...added);
        store.active = added[0].id;
        save(); renderObjectList(null); setView('diagram');
        toast(`Imported ${added.length === 1 ? `"${added[0].name}"` : added.length + ' diagrams'}` + (res.objects_added ? `, ${res.objects_added} object(s) added` : ''));
      } catch (err) {
        toast('Import failed: ' + err.message);
      }
    });
    $('tabs').addEventListener('dblclick', (ev) => {
      const el = ev.target.closest('[data-id]');
      if (!el) return;
      const t = store.tabs.find((y) => y.id === el.dataset.id);
      const name = prompt('Rename diagram', t.name);
      if (name) { t.name = name.trim(); save(); renderTabs(); }
    });

    const pick = (input, errEl) => {
      const key = resolve(input.value);
      if (!key) {
        const msg = `No device or network "${input.value}".`;
        if (errEl) { errEl.textContent = msg; errEl.hidden = false; } else toast(msg);
        return;
      }
      if (errEl) errEl.hidden = true;
      input.value = '';
      addMember(key);
    };
    for (const [inp, err] of [[$('start-input'), $('start-err')], [$('add-input'), null]]) {
      inp.addEventListener('change', () => { if (resolve(inp.value)) pick(inp, err); });
      inp.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') pick(inp, err); });
    }

    $('f-scope').value = localStorage.getItem('akvarelo:dg-scope') || 'neighbours';
    $('f-scope').addEventListener('change', () => { localStorage.setItem('akvarelo:dg-scope', $('f-scope').value); render(); });
    $('dg-btn-fit').addEventListener('click', () => cy.fit(undefined, 40));
    $('dg-btn-expand').addEventListener('click', expandAll);
    $('dg-btn-collapse').addEventListener('click', collapseAll);
    $('btn-layout').addEventListener('click', () => {
      if (confirm('Throw away the positions of this diagram and lay it out again?')) render(true);
    });

    // filter panel
    $('dg-f-port').value = filt.port; $('f-hide').value = filt.hide; $('f-expr').value = filt.expr;
    const applyFilter = async () => {
      const prev = { ...filt };
      Object.assign(filt, { port: $('dg-f-port').value, hide: $('f-hide').value, expr: $('f-expr').value, tpl: tpl ? tpl.ids() : [] });
      try {
        await loadFlows();
        $('filter-err').hidden = true;
        localStorage.setItem('akvarelo:dg-filter', JSON.stringify(filt));
        render();
      } catch (err) {
        Object.assign(filt, prev);
        $('filter-err').textContent = err.message;
        $('filter-err').hidden = false;
        await loadFlows().catch(() => {});
      }
    };
    $('filter').addEventListener('submit', (ev) => { ev.preventDefault(); applyFilter(); });
    if (window.FilterBuilder) {
      window.FilterBuilder.attach($('f-expr'), { window: () => win, apply: applyFilter });
      tpl = window.FilterBuilder.templates($('dg-templates'), { textarea: $('f-expr'), onChange: applyFilter });
      tpl.set(filt.tpl);
    }
    // the overview's advanced filter gets the builder too; Ctrl+Enter applies it there
    if (window.FilterBuilder && $('f-filter')) window.FilterBuilder.attach($('f-filter'), { window: () => $('f-window').value });
    $('f-expr').addEventListener('keydown', (ev) => { if (ev.key === 'Enter' && ev.ctrlKey) applyFilter(); });
    $('btn-filter-reset').addEventListener('click', () => {
      $('dg-f-port').value = ''; $('f-hide').value = ''; $('f-expr').value = '';
      if (tpl) tpl.set([]);
      applyFilter();
    });
    api('GET', 'api/services').then((list) => {
      $('services').innerHTML = list.map((x) => `<option value="${esc(x.name)}" label="${esc(x.name)} · ${x.port}${x.addr ? ' on ' + esc(x.addr) : ''}">`).join('');
    }).catch(() => {});
    for (const what of ['ips', 'nets']) {
      const boxes = [$('f-' + what), $('mm-' + what)];
      for (const box of boxes) {
        box.checked = shows[what];
        box.addEventListener('change', () => {
          shows[what] = box.checked;
          for (const x of boxes) x.checked = box.checked;
          localStorage.setItem('akvarelo:dg-' + what, String(box.checked));
          render();
          if ($('mm').open) previewMermaid();
        });
      }
    }
    $('btn-mermaid').addEventListener('click', previewMermaid);
    $('mm-copy').addEventListener('click', copyMermaid);
    $('mm-close').addEventListener('click', () => $('mm').close());
    $('sel').addEventListener('click', onSideClick);
    $('ignored').addEventListener('click', onSideClick);
    bindObjects();
    $('conns').addEventListener('click', onSideClick);
  }

  bind();
  document.addEventListener('kit:theme', () => { if (cy) cy.style(style()); });
  window.dg = { cy: () => cy, store, render, view: () => view, exportExcalidraw, setView }; // for poking around in the console
  Promise.all([loadState(), tpl ? tpl.ready().catch(() => {}) : null]).then(() => {
    if (!tab()) store.active = store.tabs[0]?.id || null;
    store.view ||= 'overview';
    return loadFlows();
  }).then(() => { renderObjectList(null); setView(store.view); }).catch((err) => {
    $('dg-status').textContent = 'Error: ' + err.message;
    $('dg-status').classList.add('error');
  });
})();
