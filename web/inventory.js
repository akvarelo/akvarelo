// Settings page: network list, undocumented networks, device entries, device
// services, flow exporters. The layout (section list, search) comes from kit.js.
(() => {
  'use strict';

  const { $, esc, bytes, ago, api, showErr } = Kit;

  /* ---------- networks ---------- */

  // Editable unless the server runs with -networks-readonly.
  let nets = [];
  let editable = false;

  // What routes a network. The file may name a firewall ("fw01"): any value
  // but "core" counts as one, and a name already there stays selectable.
  const GATEWAYS = { '': 'not set', fw: 'Firewall', core: 'Router / switch, no firewall' };
  const gatewayName = (g) => GATEWAYS[g] || `Firewall (${g})`;
  const gatewaySelect = (g) => `<select data-k="gateway">${[...new Set([...Object.keys(GATEWAYS), g || ''])].map((v) =>
    `<option value="${esc(v)}" ${v === (g || '') ? 'selected' : ''}>${esc(gatewayName(v))}</option>`).join('')}</select>`;

  function renderNetworks() {
    const cols = ['prefix', 'name', 'role', 'site'];
    const ph = { prefix: '192.0.2.0/24', name: 'Clients', role: 'clients', site: 'HQ' };
    $('net-body').innerHTML = nets.length ? nets.map((n, i) => editable
      ? `<tr data-i="${i}">${cols.map((k) => `<td><input data-k="${k}" value="${esc(n[k])}" placeholder="${ph[k]}"></td>`).join('')}
          <td>${gatewaySelect(n.gateway)}</td>
          <td class="acts"><button type="button" data-ndel="${i}">Remove</button></td></tr>`
      : `<tr><td><code>${esc(n.prefix)}</code></td><td>${esc(n.name)}</td><td>${esc(n.role)}</td>
          <td>${esc(n.site)}</td><td>${n.gateway ? esc(gatewayName(n.gateway)) : '<span class="muted">–</span>'}</td></tr>`).join('')
      : '<tr><td colspan="6" class="muted">No networks listed yet.</td></tr>';
    $('net-edit').hidden = !editable;
  }
  function readNetworks() {
    if (!editable) return nets;
    return [...$('net-body').querySelectorAll('tr[data-i]')].map((tr) => {
      const o = {};
      for (const i of tr.querySelectorAll('[data-k]')) o[i.dataset.k] = i.value.trim();
      return o;
    });
  }

  async function loadNetworks() {
    $('und-body').innerHTML = '<tr><td colspan="6" class="muted">loading …</td></tr>';
    try {
      const d = await api('GET', 'api/networks?window=' + $('und-window').value);
      nets = d.networks;
      editable = d.editable;
      renderNetworks();
      $('und-body').innerHTML = d.undocumented.length ? d.undocumented.map((u) => `<tr>
          <td><code>${esc(u.prefix)}</code></td><td>${u.devices}</td>
          <td class="muted">${u.sample.map(esc).join(', ')}${u.devices > u.sample.length ? ' …' : ''}</td>
          <td class="num">${bytes(u.bytes)}</td><td>${ago(u.last_seen)}</td>
          <td class="acts">${editable ? `<button type="button" data-nadd="${esc(u.prefix)}">Add to list</button>` : ''}</td></tr>`).join('')
        : '<tr><td colspan="6" class="muted">Every private address seen is covered.</td></tr>';
    } catch (err) {
      $('und-body').innerHTML = `<tr><td colspan="6" class="inv-err">${esc(err.message)}</td></tr>`;
    }
  }
  $('und-window').addEventListener('change', loadNetworks);

  function addNetwork(prefix) {
    nets = readNetworks();
    nets.push({ prefix: prefix || '', name: '', role: '', site: '', gateway: '' });
    renderNetworks();
    const inputs = $('net-body').querySelectorAll('tr:last-child input');
    (prefix ? inputs[1] : inputs[0]).focus();
  }
  $('net-add').addEventListener('click', () => addNetwork(''));
  $('und-body').addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-nadd]');
    if (!b) return;
    location.hash = '#networks';
    addNetwork(b.dataset.nadd);
    window.scrollTo(0, 0);
  });
  $('net-body').addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-ndel]');
    if (!b) return;
    nets = readNetworks();
    nets.splice(+b.dataset.ndel, 1);
    renderNetworks();
  });
  $('net-save').addEventListener('click', async () => {
    showErr('net-err');
    try {
      nets = await api('PUT', 'api/networks', readNetworks());
      renderNetworks();
      $('net-info').textContent = 'Saved.';
      loadNetworks();
    } catch (err) { showErr('net-err', err); }
  });

  /* ---------- devices ---------- */

  let devices = [];

  async function loadDevices() {
    try {
      devices = await api('GET', 'api/devices');
    } catch (err) {
      $('dev-body').innerHTML = `<tr><td colspan="6" class="inv-err">${esc(err.message)}</td></tr>`;
      return;
    }
    $('dev-body').innerHTML = devices.length ? devices.map((d) => `<tr>
        <td><code>${esc(d.addr)}</code></td><td>${esc(d.name)}</td>
        <td class="muted">${d.source === 'ptr' ? esc(d.shown) + ' · ' + ago(d.ptr_at) : ''}</td>
        <td>${(d.extra || []).map((x) => `<code>${esc(x)}</code>`).join(' ')}</td><td>${esc(d.note)}</td>
        <td class="acts"><button type="button" data-edit="${esc(d.addr)}">Edit</button>
          <button type="button" data-del="${esc(d.addr)}">Delete</button></td></tr>`).join('')
      : '<tr><td colspan="6" class="muted">No entries yet. Devices are named by reverse DNS until you enter a name.</td></tr>';
  }

  function fill(d) {
    $('d-addr').value = d.addr || '';
    $('d-name').value = d.name || '';
    $('d-extra').value = (d.extra || []).join(', ');
    $('d-note').value = d.note || '';
  }

  // edit loads what the server knows about addr into the form, including the
  // current PTR name, so a manual name can start from it.
  async function edit(addr) {
    showErr('d-err');
    try {
      const d = await api('GET', 'api/devices/' + encodeURIComponent(addr));
      const main = d.main || d.addr;
      fill(d.has_entry ? d : { addr: main });
      const src = { manual: 'name entered here', ptr: 'reverse DNS', demo: 'demo data' }[d.source];
      $('d-info').textContent = (d.main ? `${addr} is an extra address of ${d.main}. ` : '') +
        (d.shown ? `Shown as "${d.shown}" (${src}${d.ptr_at ? ', ' + ago(d.ptr_at) : ''}).` : 'No name known.');
      if (!d.has_entry && d.source === 'ptr') $('d-name').placeholder = d.shown;
      $('d-name').focus();
    } catch (err) { showErr('d-err', err); }
  }

  $('dev-body').addEventListener('click', async (ev) => {
    const e = ev.target.closest('[data-edit]');
    if (e) { edit(e.dataset.edit); return; }
    const d = ev.target.closest('[data-del]');
    if (d && confirm(`Delete the entry of ${d.dataset.del}?`)) {
      showErr('d-err');
      await api('DELETE', 'api/devices/' + encodeURIComponent(d.dataset.del)).catch((err) => showErr('d-err', err));
      loadDevices();
    }
  });

  $('d-addr').addEventListener('change', () => { if ($('d-addr').value.trim()) edit($('d-addr').value.trim()); });

  $('dev-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    showErr('d-err');
    const addr = $('d-addr').value.trim();
    const body = {
      name: $('d-name').value.trim(),
      extra: $('d-extra').value.split(/[\s,;]+/).filter(Boolean),
      note: $('d-note').value.trim(),
    };
    try {
      await api('PUT', 'api/devices/' + encodeURIComponent(addr), body);
      fill({});
      $('d-info').textContent = `Saved ${addr}.`;
      loadDevices();
    } catch (err) { showErr('d-err', err); }
  });

  // #devices&addr=192.0.2.1 opens the form for that device (link from the graph).
  function fromHash() {
    const m = location.hash.match(/[#&]addr=([^&]+)/);
    if (m) edit(decodeURIComponent(m[1]));
  }

  /* ---------- device services ---------- */

  let svcs = [];
  let cands = [];

  function renderServices() {
    $('svc-body').innerHTML = svcs.length ? svcs.map((v, i) => `<tr data-i="${i}">
        <td><input data-k="addr" aria-label="Address" value="${esc(v.addr)}" placeholder="192.0.2.25"></td>
        <td>${v.device ? esc(v.device) : '<span class="muted">–</span>'}</td>
        <td><select data-k="proto" aria-label="Protocol">${['tcp', 'udp'].map((p) => `<option ${p === v.proto ? 'selected' : ''}>${p}</option>`).join('')}</select></td>
        <td><input data-k="port" aria-label="Port" type="number" min="1" max="65535" value="${v.port || ''}" placeholder="50421"></td>
        <td><input data-k="name" aria-label="Service" value="${esc(v.name)}" placeholder="MSSQL" maxlength="40"></td>
        <td class="acts"><button type="button" data-sdel="${i}">Remove</button></td></tr>`).join('')
      : '<tr><td colspan="6" class="muted">No services named yet.</td></tr>';
  }
  function readServices() {
    return [...$('svc-body').querySelectorAll('tr[data-i]')].map((tr) => {
      const o = { device: svcs[+tr.dataset.i].device };
      for (const i of tr.querySelectorAll('[data-k]')) o[i.dataset.k] = i.value.trim();
      o.port = +o.port || 0;
      return o;
    });
  }
  function renderCandidates() {
    const listed = new Set(svcs.map((v) => `${v.addr} ${v.proto}/${v.port}`));
    $('cand-body').innerHTML = cands.length ? cands.map((c, i) => `<tr>
        <td><code>${esc(c.addr)}</code></td><td>${c.name ? esc(c.name) : '<span class="muted">–</span>'}</td>
        <td>${esc(c.proto)}/${c.port}</td><td class="num">${c.clients}</td><td class="num">${bytes(c.bytes)}</td>
        <td>${c.guess ? `${esc(c.guess)} <span class="muted">${esc(c.reason)}</span>` : '<span class="muted">–</span>'}</td>
        <td class="acts">${listed.has(`${c.addr} ${c.proto}/${c.port}`) ? '' : `<button type="button" data-sadd="${i}">Name it</button>`}</td></tr>`).join('')
      : '<tr><td colspan="7" class="muted">Nothing found.</td></tr>';
  }
  async function loadServices() {
    try {
      svcs = await api('GET', 'api/device-services');
      renderServices();
    } catch (err) { showErr('svc-err', err); }
    loadCandidates();
  }
  async function loadCandidates() {
    $('cand-body').innerHTML = '<tr><td colspan="7" class="muted">loading …</td></tr>';
    try {
      cands = await api('GET', 'api/device-services/candidates');
      renderCandidates();
    } catch (err) {
      $('cand-body').innerHTML = `<tr><td colspan="7" class="inv-err">${esc(err.message)}</td></tr>`;
    }
  }
  function addService(c) {
    svcs = readServices();
    svcs.push(c ? { addr: c.addr, device: c.name, proto: c.proto, port: c.port, name: c.guess || '' }
      : { addr: '', device: '', proto: 'tcp', port: 0, name: '' });
    renderServices();
    renderCandidates();
    $('svc-info').textContent = 'Not saved yet.';
    $('svc-body').querySelector(`tr:last-child [data-k=${c ? 'name' : 'addr'}]`).focus();
  }
  $('svc-add').addEventListener('click', () => addService());
  $('cand-body').addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-sadd]');
    if (b) addService(cands[+b.dataset.sadd]);
  });
  $('svc-body').addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-sdel]');
    if (!b) return;
    svcs = readServices();
    svcs.splice(+b.dataset.sdel, 1);
    renderServices();
    renderCandidates();
    $('svc-info').textContent = 'Not saved yet.';
  });
  $('svc-save').addEventListener('click', async () => {
    showErr('svc-err');
    try {
      svcs = await api('PUT', 'api/device-services', readServices().map(({ addr, proto, port, name }) => ({ addr, proto, port, name })));
      renderServices();
      $('svc-info').textContent = 'Saved.';
      loadCandidates();
    } catch (err) { showErr('svc-err', err); }
  });

  /* ---------- flow exporters ---------- */

  let exps = [];
  let seen = [];

  function renderExporters() {
    $('exp-body').innerHTML = exps.length ? exps.map((e, i) => `<tr data-i="${i}">
        <td><input data-k="addr" value="${esc(e.addr)}" placeholder="192.0.2.1"></td>
        <td><input data-k="name" value="${esc(e.name)}" placeholder="core01"></td>
        <td><input data-k="sampling" type="number" min="0" value="${e.sampling || ''}" placeholder="sent by the exporter"></td>
        <td class="acts"><button type="button" data-edel="${i}">Remove</button></td></tr>`).join('')
      : '<tr><td colspan="4" class="muted">No exporters named yet.</td></tr>';
  }
  function readExporters() {
    return [...$('exp-body').querySelectorAll('tr[data-i]')].map((tr) => {
      const o = {};
      for (const i of tr.querySelectorAll('input')) o[i.dataset.k] = i.value.trim();
      o.sampling = +o.sampling || 0;
      return o;
    });
  }
  function renderSeen() {
    const named = new Set(exps.map((e) => e.addr));
    $('seen-body').innerHTML = seen.length ? seen.map((x) => `<tr>
        <td><code>${esc(x.addr)}</code></td><td>${x.name && x.name !== x.addr ? esc(x.name) : '<span class="muted">unnamed</span>'}</td>
        <td class="num">${x.flows.toLocaleString()}</td><td>${ago(x.last)}</td>
        <td class="acts">${named.has(x.addr) || $('exp-managed').hidden ? '' : `<button type="button" data-eadd="${esc(x.addr)}">Name it</button>`}</td></tr>`).join('')
      : '<tr><td colspan="5" class="muted">No flows in the last 24 h.</td></tr>';
  }
  async function loadExporters() {
    $('seen-body').innerHTML = '<tr><td colspan="5" class="muted">loading …</td></tr>';
    try {
      const d = await api('GET', 'api/exporters');
      $('exp-managed').hidden = !d.managed;
      $('exp-unmanaged').hidden = d.managed;
      exps = d.exporters;
      seen = d.seen;
      renderExporters();
      renderSeen();
      if (d.seen_error) $('seen-body').innerHTML = `<tr><td colspan="5" class="inv-err">${esc(d.seen_error)}</td></tr>`;
    } catch (err) {
      $('seen-body').innerHTML = `<tr><td colspan="5" class="inv-err">${esc(err.message)}</td></tr>`;
    }
  }
  function addExporter(addr) {
    exps = readExporters();
    exps.push({ addr: addr || '', name: '', sampling: 0 });
    renderExporters();
    const inputs = $('exp-body').querySelectorAll('tr:last-child input');
    (addr ? inputs[1] : inputs[0]).focus();
  }
  $('exp-add').addEventListener('click', () => addExporter(''));
  $('seen-body').addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-eadd]');
    if (b) addExporter(b.dataset.eadd);
  });
  $('exp-body').addEventListener('click', (ev) => {
    const b = ev.target.closest('[data-edel]');
    if (!b) return;
    exps = readExporters();
    exps.splice(+b.dataset.edel, 1);
    renderExporters();
  });
  $('exp-save').addEventListener('click', async () => {
    showErr('exp-err');
    try {
      exps = await api('PUT', 'api/exporters', readExporters());
      renderExporters();
      renderSeen();
      $('exp-info').textContent = 'Saved. New flows carry the names within a minute.';
    } catch (err) { showErr('exp-err', err); }
  });

  Kit.settings();
  window.addEventListener('hashchange', fromHash);
  fromHash();
  loadNetworks();
  loadDevices();
  loadServices();
  loadExporters();
})();
