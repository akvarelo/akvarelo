// Filter builder: a small pop-up that writes filter expressions for a
// textarea. Every textarea with data-filter-builder gets a "Build …" link.
// Values are suggested from the flows the server knows; each condition only
// suggests what still fits the other conditions, so SrcAddr = dc01 followed
// by Port offers dc01's ports.
(() => {
  'use strict';

  const { esc, bytes, api } = Kit;
  const lc = (s) => String(s ?? '').toLowerCase();

  // field -> row keys it reads, and its kind. Without keys the flow table
  // does not carry the value: no suggestions, and it does not narrow others.
  // kind 'enum' has a fixed list of values to pick from.
  const FIELDS = {
    Addr: { keys: ['srcAddr', 'dstAddr'], kind: 'addr', hint: 'either end' },
    SrcAddr: { keys: ['srcAddr'], kind: 'addr' },
    DstAddr: { keys: ['dstAddr'], kind: 'addr' },
    Name: { keys: ['srcName', 'dstName'], kind: 'str', hint: 'either end' },
    SrcName: { keys: ['srcName'], kind: 'str' },
    DstName: { keys: ['dstName'], kind: 'str' },
    Group: { keys: ['srcGroup', 'dstGroup'], kind: 'str', hint: 'either end' },
    SrcGroup: { keys: ['srcGroup'], kind: 'str' },
    DstGroup: { keys: ['dstGroup'], kind: 'str' },
    Site: { keys: ['srcSite', 'dstSite'], kind: 'str', hint: 'either end' },
    SrcSite: { keys: ['srcSite'], kind: 'str' },
    DstSite: { keys: ['dstSite'], kind: 'str' },
    Role: { keys: ['srcRole', 'dstRole'], kind: 'str', hint: 'either end' },
    SrcRole: { keys: ['srcRole'], kind: 'str' },
    DstRole: { keys: ['dstRole'], kind: 'str' },
    Port: { keys: ['port'], kind: 'num' },
    Proto: { keys: ['proto'], kind: 'str' },
    Service: { keys: ['service'], kind: 'str' },
    Path: { keys: ['path'], kind: 'enum', hint: 'way through the network', values: [
      ['firewall', 'through the firewall'], ['routed', 'routed without a firewall'],
      ['internet', 'to or from the internet'], ['local', 'inside one network']] },
    Bytes: { keys: ['bytes'], kind: 'num', noSuggest: true },
    SrcAS: { keys: [], kind: 'num', noSuggest: true },
    DstAS: { keys: [], kind: 'num', noSuggest: true },
    Exporter: { keys: [], kind: 'str', noSuggest: true },
  };
  const OPS = {
    addr: ['=', '!=', 'IN', 'NOT IN'],
    str: ['=', '!=', 'IN', 'NOT IN', 'LIKE'],
    enum: ['=', '!='],
    num: ['=', '!=', 'IN', 'NOT IN', '>', '>=', '<', '<='],
  };

  /* ---------- data ---------- */

  let rows = null;
  let rowsWindow = null;
  async function loadRows(win) {
    if (rows && rowsWindow === win) return rows;
    const q = new URLSearchParams({ by: 'device', limit: '5000', window: win || '24h' });
    const body = await api('GET', 'api/flows?' + q);
    rows = body.rows; rowsWindow = win;
    return rows;
  }

  function ip4(a) {
    const p = String(a).split('.');
    if (p.length !== 4 || p.some((x) => !/^\d{1,3}$/.test(x))) return null;
    return p.reduce((n, x) => n * 256 + Number(x), 0);
  }

  const values = (c) => (c.op === 'IN' || c.op === 'NOT IN' ? c.value.split(',') : [c.value])
    .map((x) => x.trim()).filter(Boolean);

  function valueHit(kind, v, x) {
    if (x === undefined || x === null) return false;
    if (kind === 'num') return Number(x) === Number(v);
    if (kind === 'addr' && v.includes('/')) {
      const [base, bits] = v.split('/');
      const a = ip4(x); const b = ip4(base);
      if (a === null || b === null) return false;
      const div = 2 ** (32 - Number(bits));
      return Math.floor(a / div) === Math.floor(b / div);
    }
    return lc(x) === lc(v);
  }

  // condHit evaluates one complete condition against a row, roughly like the
  // server does. It only steers suggestions, so rough is fine.
  function condHit(c, r) {
    const f = FIELDS[c.field];
    if (!f.keys.length) return true;
    const vs = values(c);
    const xs = f.keys.map((k) => r[k]);
    switch (c.op) {
      case '=': case 'IN': return xs.some((x) => vs.some((v) => valueHit(f.kind, v, x)));
      case '!=': case 'NOT IN': return !xs.some((x) => vs.some((v) => valueHit(f.kind, v, x)));
      case 'LIKE': {
        const re = new RegExp('^' + lc(c.value).replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/%/g, '.*').replace(/_/g, '.') + '$');
        return xs.some((x) => re.test(lc(x)));
      }
      default: {
        const v = Number(c.value);
        return xs.some((x) => ({ '>': x > v, '>=': x >= v, '<': x < v, '<=': x <= v }[c.op]));
      }
    }
  }

  // usable: Path only means something once a network has a gateway set.
  const usable = (name) => name !== 'Path' || !rows || rows.some((r) => r.path);

  // valueInput: a list for fixed values, else a text field with suggestions.
  const valueInput = (c) => (FIELDS[c.field].kind === 'enum'
    ? `<select data-k="pick">${FIELDS[c.field].values.map(([v, label]) =>
      `<option value="${v}" ${v === c.value ? 'selected' : ''}>${label}</option>`).join('')}</select>`
    : `<input data-k="value" value="${esc(c.value)}" placeholder="${c.op.includes('IN') ? 'a, b, c' : 'type to search'}" autocomplete="off"><div class="fb-sug" hidden></div>`);

  const complete = (c) => c.field && c.op && values(c).length;

  // suggest lists the values of condition i's field over the rows the other
  // conditions keep (when they are joined by AND).
  function suggest(st, i) {
    const c = st.conds[i];
    const f = FIELDS[c.field];
    if (!rows || f.noSuggest) return [];
    const others = st.join === 'AND' ? st.conds.filter((x, j) => j !== i && complete(x)) : [];
    const out = new Map();
    const add = (value, label, bytes) => {
      if (value === '' || value === undefined || value === null) return;
      const k = String(value);
      if (!out.has(k)) out.set(k, { value: k, label, bytes: 0 });
      out.get(k).bytes += bytes;
    };
    for (const r of rows) {
      if (!others.every((o) => condHit(o, r))) continue;
      for (const key of f.keys) {
        const end = key.slice(0, 3); // src / dst
        if (f.kind === 'addr') add(r[key], [r[end + 'Name'], r[end + 'Group']].filter(Boolean).join(' · '), r.bytes);
        else if (key === 'port') add(r.port, `${r.proto}${r.service ? ' · ' + r.service : ''}`, r.bytes);
        else if (key.endsWith('Name')) add(r[key], r[end + 'Addr'], r.bytes);
        else add(r[key], '', r.bytes);
      }
    }
    return [...out.values()].sort((a, b) => b.bytes - a.bytes);
  }

  /* ---------- expression ---------- */

  function quote(kind, v) {
    if (kind === 'num' || kind === 'addr') return v;
    return JSON.stringify(v);
  }

  function exprOf(st) {
    const parts = st.conds.filter(complete).map((c) => {
      const kind = FIELDS[c.field].kind;
      const vs = values(c).map((v) => quote(kind, v));
      if (c.op === 'IN' || c.op === 'NOT IN') return `${c.field} ${c.op} (${vs.join(', ')})`;
      return `${c.field} ${c.op} ${vs[0]}`;
    });
    if (parts.length > 1 && st.join === 'OR') return '(' + parts.join(' OR ') + ')';
    return parts.join(' AND ');
  }

  /* ---------- pop-up ---------- */

  let pop = null;

  function close() { if (pop) { pop.el.remove(); pop = null; } }

  function open(ta, opts) {
    close();
    const st = { join: 'AND', conds: [{ field: 'SrcAddr', op: '=', value: '' }] };
    const el = document.createElement('div');
    el.className = 'fb-pop';
    document.body.appendChild(el);
    pop = { el, st, ta };
    const r = ta.getBoundingClientRect();
    el.style.left = Math.min(r.left, window.innerWidth - 470) + 'px';
    el.style.top = Math.min(r.bottom + 6, window.innerHeight - 380) + 'px';

    const draw = (focus) => {
      el.innerHTML = `
        <header><b>Build filter</b>
          <select data-k="join"><option value="AND" ${st.join === 'AND' ? 'selected' : ''}>all must match (AND)</option>
            <option value="OR" ${st.join === 'OR' ? 'selected' : ''}>any may match (OR)</option></select>
          <span class="fb-x" data-k="close" title="Close">×</span></header>
        ${st.conds.map((c, i) => `
          <div class="fb-row" data-i="${i}">
            <select data-k="field">${Object.entries(FIELDS).filter(([n]) => usable(n)).map(([n, f]) =>
              `<option value="${n}" ${n === c.field ? 'selected' : ''}>${n}${f.hint ? ' (' + f.hint + ')' : ''}</option>`).join('')}</select>
            <select data-k="op">${OPS[FIELDS[c.field].kind].map((o) => `<option ${o === c.op ? 'selected' : ''}>${o}</option>`).join('')}</select>
            <span class="fb-val">${valueInput(c)}</span>
            <span class="fb-x" data-k="del" title="Remove">×</span>
          </div>`).join('')}
        <button type="button" data-k="add">+ condition</button>
        <code class="fb-prev">${esc(exprOf(st)) || '<span class="muted">…</span>'}</code>
        <p class="fb-note muted">${rows ? '' : 'loading suggestions …'}</p>
        <footer>
          <button type="button" class="primary" data-k="apply">${ta.value.trim() ? 'Add with AND + apply' : 'Apply'}</button>
          ${ta.value.trim() ? '<button type="button" data-k="replace">Replace + apply</button>' : ''}
          <button type="button" data-k="insert">Only insert</button>
        </footer>`;
      if (focus !== undefined) {
        const inp = el.querySelector(`.fb-row[data-i="${focus}"] input`);
        if (inp) { inp.focus(); inp.setSelectionRange(inp.value.length, inp.value.length); }
      }
    };
    const preview = () => { el.querySelector('.fb-prev').innerHTML = esc(exprOf(st)) || '<span class="muted">…</span>'; };

    // the suggestion list works on the token after the last comma
    let sugIdx = -1;
    const showSug = (inp) => {
      const i = Number(inp.closest('.fb-row').dataset.i);
      const c = st.conds[i];
      const box = inp.nextElementSibling;
      const multi = c.op.includes('IN');
      const parts = inp.value.split(',');
      const tok = lc((multi ? parts[parts.length - 1] : inp.value).trim());
      const taken = new Set(multi ? parts.slice(0, -1).map((x) => x.trim()) : []);
      const list = suggest(st, i).filter((s) => !taken.has(s.value) &&
        (!tok || lc(s.value).includes(tok) || lc(s.label).includes(tok))).slice(0, 14);
      sugIdx = -1;
      box.innerHTML = list.map((s) => `<div data-v="${esc(s.value)}"><b>${esc(s.value)}</b>
        <span class="muted">${esc(s.label)}</span><span class="muted fb-b">${bytes(s.bytes)}</span></div>`).join('');
      box.hidden = !list.length;
    };
    const pickSug = (inp, v) => {
      const i = Number(inp.closest('.fb-row').dataset.i);
      const c = st.conds[i];
      if (c.op.includes('IN')) {
        const parts = inp.value.split(',').slice(0, -1).map((x) => x.trim()).filter(Boolean);
        inp.value = [...parts, v].join(', ') + ', ';
      } else inp.value = v;
      c.value = inp.value.replace(/,\s*$/, '');
      preview();
      if (c.op.includes('IN')) showSug(inp); else inp.nextElementSibling.hidden = true;
      inp.focus();
    };

    const finish = (mode) => {
      const e = exprOf(st);
      if (!e) { close(); return; }
      const cur = ta.value.trim();
      ta.value = mode !== 'replace' && cur ? `(${cur}) AND ${e}` : e;
      ta.dispatchEvent(new Event('input', { bubbles: true }));
      close();
      if (mode === 'insert') { ta.focus(); return; }
      if (opts.apply) opts.apply();
      else ta.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, bubbles: true }));
    };

    el.addEventListener('change', (ev) => {
      const k = ev.target.dataset.k;
      if (k === 'join') { st.join = ev.target.value; draw(); return; }
      const row = ev.target.closest('.fb-row');
      if (!row) return;
      const c = st.conds[Number(row.dataset.i)];
      if (k === 'field') {
        c.field = ev.target.value;
        if (!OPS[FIELDS[c.field].kind].includes(c.op)) c.op = '=';
        c.value = FIELDS[c.field].values?.[0][0] || '';
        draw(Number(row.dataset.i));
      } else if (k === 'pick') {
        c.value = ev.target.value;
        preview();
      } else if (k === 'op') {
        c.op = ev.target.value;
        draw(Number(row.dataset.i));
      }
    });
    el.addEventListener('input', (ev) => {
      if (ev.target.dataset.k !== 'value') return;
      const c = st.conds[Number(ev.target.closest('.fb-row').dataset.i)];
      c.value = ev.target.value.replace(/,\s*$/, '');
      preview();
      showSug(ev.target);
    });
    el.addEventListener('focusin', (ev) => { if (ev.target.dataset.k === 'value') showSug(ev.target); });
    el.addEventListener('focusout', (ev) => {
      if (ev.target.dataset.k === 'value') setTimeout(() => { if (ev.target.nextElementSibling) ev.target.nextElementSibling.hidden = true; }, 150);
    });
    el.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape') { close(); ta.focus(); return; }
      const inp = ev.target;
      if (inp.dataset.k !== 'value') return;
      const box = inp.nextElementSibling;
      const items = [...box.children];
      if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
        ev.preventDefault();
        if (!items.length) return;
        sugIdx = (sugIdx + (ev.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
        items.forEach((x, j) => x.classList.toggle('on', j === sugIdx));
        items[sugIdx].scrollIntoView({ block: 'nearest' });
      } else if (ev.key === 'Enter') {
        ev.preventDefault();
        if (!box.hidden && sugIdx >= 0) pickSug(inp, items[sugIdx].dataset.v);
        else finish('apply');
      }
    });
    el.addEventListener('mousedown', (ev) => {
      const s = ev.target.closest('[data-v]');
      if (s) { ev.preventDefault(); pickSug(s.closest('.fb-val').querySelector('input'), s.dataset.v); }
    });
    el.addEventListener('click', (ev) => {
      const k = ev.target.dataset.k;
      if (k === 'close') close();
      else if (k === 'add') { st.conds.push({ field: 'Port', op: '=', value: '' }); draw(st.conds.length - 1); }
      else if (k === 'del') {
        st.conds.splice(Number(ev.target.closest('.fb-row').dataset.i), 1);
        if (!st.conds.length) st.conds.push({ field: 'SrcAddr', op: '=', value: '' });
        draw();
      } else if (k === 'apply' || k === 'replace' || k === 'insert') finish(k);
    });

    draw(0);
    loadRows(opts.window ? opts.window() : '24h').then(() => {
      if (pop && pop.el === el) {
        el.querySelector('.fb-note').textContent = '';
        if (!usable('Path')) el.querySelectorAll('option[value="Path"]:not(:checked)').forEach((o) => o.remove());
        const inp = el.querySelector('input:focus');
        if (inp) showSug(inp);
      }
    }).catch((err) => { if (pop && pop.el === el) el.querySelector('.fb-note').textContent = 'No suggestions: ' + err.message; });
  }

  document.addEventListener('mousedown', (ev) => {
    if (pop && !pop.el.contains(ev.target) && !ev.target.closest('.fb-open')) close();
  });

  // attach adds the "Build …" link under a textarea. opts.window() names the
  // time window for suggestions, opts.apply() applies the filter.
  function attach(ta, opts = {}) {
    const a = document.createElement('button');
    a.type = 'button';
    a.className = 'fb-open';
    a.textContent = '＋ Build filter …';
    a.title = 'Build a condition with suggestions';
    a.addEventListener('click', () => (pop && pop.ta === ta ? close() : open(ta, opts)));
    ta.insertAdjacentElement('afterend', a);
  }

  /* ---------- filter templates ----------
     Named expressions from /api/filter-templates, switched on by checkbox.
     Built-in ones come with the server; own ones are saved from a textarea. */

  let tplCache = null;
  const tplLoad = (fresh) => (tplCache && !fresh ? tplCache : (tplCache = api('GET', 'api/filter-templates')));
  const lists = new Set(); // every rendered list, refreshed after a change

  // templates renders the list into box. opts.textarea is the expression to
  // save as a template, opts.onChange() runs when the selection changes.
  // Returns { expr(), ids(), set(ids) }.
  function templates(box, opts = {}) {
    let on = new Set();
    let all = [];
    const render = () => {
      box.innerHTML = all.map((t) => `<label class="check ft-item" title="${esc(t.expr)}">
          <input type="checkbox" data-id="${esc(t.id)}" ${on.has(t.id) ? 'checked' : ''}><span>${esc(t.name)}</span>
          ${t.builtin ? '' : `<button type="button" class="ft-del" data-id="${esc(t.id)}" title="Delete template">×</button>`}
        </label>`).join('') +
        (opts.textarea ? '<button type="button" class="fb-open ft-save">＋ Save filter as template …</button>' : '');
    };
    const refresh = (fresh) => tplLoad(fresh).then((list) => {
      all = list;
      on = new Set([...on].filter((id) => all.some((t) => t.id === id)));
      render();
    }).catch(() => { box.textContent = 'Templates not available'; });
    lists.add(refresh);
    box.addEventListener('change', (ev) => {
      const id = ev.target.dataset.id;
      if (!id) return;
      if (ev.target.checked) on.add(id); else on.delete(id);
      if (opts.onChange) opts.onChange();
    });
    box.addEventListener('click', async (ev) => {
      const del = ev.target.closest('.ft-del');
      if (del) {
        ev.preventDefault();
        const t = all.find((x) => x.id === del.dataset.id);
        if (!t || !confirm(`Delete template "${t.name}"?`)) return;
        try { await api('DELETE', 'api/filter-templates/' + encodeURIComponent(t.id)); } catch (err) { alert('Not deleted: ' + err.message); return; }
        const was = on.delete(t.id);
        tplCache = null; lists.forEach((f) => f(true));
        if (was && opts.onChange) opts.onChange();
        return;
      }
      if (ev.target.closest('.ft-save')) {
        const expr = opts.textarea.value.trim();
        if (!expr) { alert('Write a filter first, then save it as a template.'); return; }
        const name = prompt('Template name', '');
        if (!name) return;
        const id = 'u' + Date.now().toString(36);
        try { await api('PUT', 'api/filter-templates/' + id, { name, expr }); } catch (err) { alert('Not saved: ' + err.message); return; }
        tplCache = null; lists.forEach((f) => f(true));
      }
    });
    refresh();
    return {
      ids: () => [...on],
      set: (ids) => { on = new Set(ids); render(); },
      expr: () => all.filter((t) => on.has(t.id)).map((t) => `(${t.expr})`).join(' AND '),
      ready: () => tplLoad(),
    };
  }

  window.FilterBuilder = { attach, close, templates };
})();
