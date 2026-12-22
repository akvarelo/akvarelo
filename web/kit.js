// kit.js: header, settings layout and small helpers shared by Akvarelo, Akvokluzo and the appliance.
// Source: appliance/ui/kit.js; copied into each tool by ui/sync.sh, do not
// edit the copies.
//
// A page puts <header class="topbar" data-page="…"></header> first in the
// body and loads kit.js and then its tool's nav.js right after it, which
// calls Kit.header({...}). The header is there before the first paint.
//
// All URLs are relative, so a tool works on / as well as below a path
// such as /akvarelo/ behind the appliance's proxy.
(() => {
  'use strict';

  // When the login session ends, the proxy in front (Authelia) answers API
  // calls with a redirect to its login page, which fetch reports as a bare
  // network error. Stop at the redirect and reload: the reload shows the
  // login and comes back here.
  const plainFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === 'string' ? input : input.url, location.href);
    if (url.origin !== location.origin || init.redirect) return plainFetch(input, init);
    const res = await plainFetch(input, { ...init, redirect: 'manual' });
    if (res.type === 'opaqueredirect') {
      location.reload();
      return new Promise(() => {});
    }
    return res;
  };

  const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) =>
    ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

  const $ = (id) => document.getElementById(id);

  const num = (n) => (n ?? 0).toLocaleString('en-US');

  // bytes: 1234567 -> "1.2 MB" (steps of 1000).
  const bytes = (n) => {
    const u = ['B', 'kB', 'MB', 'GB', 'TB', 'PB'];
    let i = 0;
    for (n = Number(n) || 0; n >= 1000 && i < u.length - 1; i++) n /= 1000;
    return `${n.toFixed(i && n < 10 ? 1 : 0)} ${u[i]}`;
  };

  const ago = (t) => {
    if (!t) return '';
    const s = (Date.now() - new Date(t)) / 1000;
    if (s < 90) return 'just now';
    if (s < 5400) return `${Math.round(s / 60)} min ago`;
    if (s < 129600) return `${Math.round(s / 3600)} h ago`;
    return `${Math.round(s / 86400)} d ago`;
  };

  // api calls a JSON API and returns the answer (null for 204); errors
  // carry the server's message. opts: raw sends body as it is (a file),
  // keepalive lets the request outlive the page.
  async function api(method, url, body, opts = {}) {
    const json = body !== undefined && !opts.raw;
    const res = await fetch(url, {
      method,
      headers: json ? { 'Content-Type': 'application/json' } : {},
      body: json ? JSON.stringify(body) : body,
      keepalive: !!opts.keepalive,
    });
    if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || res.statusText || `error ${res.status}`);
    return res.status === 204 ? null : res.json();
  }

  // toast shows a short message in the page's #toast (or the element id).
  function toast(msg, id = 'toast') {
    const t = $(id);
    t.textContent = msg;
    t.hidden = false;
    clearTimeout(t._h);
    t._h = setTimeout(() => { t.hidden = true; }, 4000);
  }

  // showErr shows err in the element id; without err it hides the element.
  function showErr(id, err) {
    $(id).textContent = err ? err.message : '';
    $(id).hidden = !err;
  }

  const GEAR = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/></svg>`;
  const SUN = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/></svg>`;
  const MOON = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9z"/></svg>`;
  const LOGOUT = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/></svg>`;
  const APPS = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/></svg>`;

  // header renders the top bar.
  //   name      tool name ("Akvarelo")
  //   logo      SVG markup
  //   pages     [[id, href, label], ...] for the page tabs; one page: none
  //   settings  href of the tool's settings page, or null
  //   health    URL answering {version, mode?, home?, logout?}: home is
  //             the launcher's URL (behind the appliance), shown as apps
  //             icon; logout the login proxy's logout URL
  function header(cfg) {
    const head = document.querySelector('header.topbar[data-page]');
    if (!head) return;
    const page = head.dataset.page;
    const pages = cfg.pages || [];
    const first = pages.length ? pages[0][1] : './';
    head.innerHTML = `
      <a class="home" href="${esc(first)}">${cfg.logo || ''}<h1>${esc(cfg.name)}</h1></a>
      ${pages.length > 1 ? `<nav>${pages.map(([id, href, label]) =>
        `<a href="${esc(href)}"${id === page ? ' class="on" aria-current="page"' : ''}>${esc(label)}</a>`).join('')}</nav>` : ''}
      <span class="spacer"></span>
      <span class="tools">
        <a class="icon-btn" id="btn-apps" hidden title="All apps" aria-label="All apps">${APPS}</a>
        ${cfg.settings ? `<a class="icon-btn${page === 'settings' ? ' on' : ''}" id="btn-settings" href="${esc(cfg.settings)}" title="Settings" aria-label="Settings">${GEAR}</a>` : ''}
        <button type="button" class="icon-btn" id="btn-theme" title="Switch light / dark" aria-label="Switch light / dark"></button>
        <a class="icon-btn" id="btn-logout" hidden title="Log out" aria-label="Log out">${LOGOUT}</a>
      </span>`;

    const ver = document.createElement('div');
    ver.className = 'ver-tag';
    ver.id = 'mode-line';
    document.body.appendChild(ver);

    if (cfg.health) {
      fetch(cfg.health).then((r) => r.json()).then((h) => {
        ver.textContent = 'v' + h.version + (h.mode === 'demo' ? ' · demo data' : '');
        if (h.setup_done === false) return; // appliance before its setup: no launcher, no login
        if (h.home) {
          const apps = head.querySelector('#btn-apps');
          apps.href = h.home;
          apps.hidden = false;
        }
        if (h.logout) {
          const out = head.querySelector('#btn-logout');
          out.href = h.logout;
          out.hidden = false;
        }
      }).catch(() => {});
    }

    theme();
  }

  // dark reports the theme in effect: the chosen one, else the system's.
  const dark = () => (document.documentElement.dataset.theme ||
    (matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark')) === 'dark';

  // theme wires the theme button. The choice is one for all tools on this
  // host and applies to every open tab at once. A page that draws with the
  // colours itself (canvas) listens for the document event kit:theme. The
  // key is also read by a line in each page's head, before the first paint.
  const THEME = 'kit:theme';
  function theme() {
    const btn = document.getElementById('btn-theme');
    const show = () => {
      btn.innerHTML = dark() ? MOON : SUN;
      document.dispatchEvent(new Event('kit:theme'));
    };
    btn.addEventListener('click', () => {
      const t = dark() ? 'light' : 'dark';
      document.documentElement.dataset.theme = t;
      localStorage.setItem(THEME, JSON.stringify(t));
      show();
    });
    window.addEventListener('storage', (ev) => {
      if (ev.key !== THEME || !ev.newValue) return;
      document.documentElement.dataset.theme = JSON.parse(ev.newValue);
      show();
    });
    matchMedia('(prefers-color-scheme: light)').addEventListener('change', show);
    show();
  }

  // settings turns a page into the settings layout: a list of the
  // sections on the left with a search field, one section on the right.
  //
  //   <div class="settings">
  //     <aside class="set-nav"></aside>
  //     <main class="set-body">
  //       <section class="set-section" id="networks" data-title="Networks"
  //                data-keywords="prefix gateway">…</section> …
  //
  // The section comes from the location hash (#networks, also
  // #devices&addr=…); searching shows every section whose text matches.
  // onShow(id) runs when a section is shown.
  function settings(opts = {}) {
    const nav = document.querySelector('.set-nav');
    const sections = [...document.querySelectorAll('.set-section')];
    if (!nav || !sections.length) return;
    nav.innerHTML = `<input type="search" id="set-search" placeholder="Search settings" autocomplete="off">
      <nav id="set-links"></nav><p class="set-empty" id="set-none" hidden>Nothing found.</p>`;
    const links = nav.querySelector('#set-links');
    let group = null;
    for (const s of sections) {
      if (s.dataset.group && s.dataset.group !== group) {
        group = s.dataset.group;
        links.insertAdjacentHTML('beforeend', `<div class="set-group">${esc(group)}</div>`);
      }
      const title = s.dataset.title || (s.querySelector('h2') || {}).textContent || s.id;
      links.insertAdjacentHTML('beforeend', `<a href="#${esc(s.id)}" data-id="${esc(s.id)}">${esc(title)}</a>`);
    }
    const search = nav.querySelector('#set-search');
    const current = () => {
      const id = location.hash.slice(1).split('&')[0];
      return sections.some((s) => s.id === id) ? id : sections[0].id;
    };
    const clearMarks = () => {
      for (const m of document.querySelectorAll('mark.kit-hit')) m.replaceWith(...m.childNodes);
    };
    const mark = (root, q) => {
      const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
        acceptNode: (n) => (n.parentElement.closest('script, style, option, textarea, mark') ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT),
      });
      const hits = [];
      for (let n = walk.nextNode(); n; n = walk.nextNode()) {
        if (n.nodeValue.toLowerCase().includes(q)) hits.push(n);
      }
      for (const n of hits) {
        const i = n.nodeValue.toLowerCase().indexOf(q);
        const r = document.createRange();
        r.setStart(n, i); r.setEnd(n, i + q.length);
        const m = document.createElement('mark'); m.className = 'kit-hit';
        r.surroundContents(m);
      }
    };
    let shown = null;
    const show = () => {
      clearMarks();
      const q = search.value.trim().toLowerCase();
      let any = false;
      for (const s of sections) {
        const text = ((s.dataset.title || '') + ' ' + (s.dataset.keywords || '') + ' ' + s.textContent).toLowerCase();
        const on = q ? text.includes(q) : s.id === current();
        s.hidden = !on;
        any = any || on;
        const a = links.querySelector(`a[data-id="${s.id}"]`);
        a.hidden = !!q && !on;
        a.classList.toggle('on', !q && s.id === current());
        if (on && q) mark(s, q);
      }
      nav.querySelector('#set-none').hidden = any;
      const id = q ? null : current();
      if (id && id !== shown && opts.onShow) opts.onShow(id);
      shown = id;
    };
    search.addEventListener('input', show);
    links.addEventListener('click', () => { if (search.value) { search.value = ''; } setTimeout(show); });
    window.addEventListener('hashchange', show);
    show();
  }

  window.Kit = { header, settings, $, esc, num, bytes, ago, api, toast, showErr };
})();
