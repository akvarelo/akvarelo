// nav.js: Akvarelo's header (see kit.js). The gear opens the settings
// (settings: networks, devices, exporters); the graph page owns its theme switch
// (Cytoscape restyles on a change).
(() => {
  'use strict';

  const LOGO = `<svg class="brand-mark" viewBox="0 0 256 256" aria-hidden="true">
    <circle cx="128" cy="128" r="92" fill="none" stroke="currentColor" stroke-opacity=".45" stroke-width="4" stroke-dasharray="10 11" stroke-linecap="round"/>
    <circle cx="128" cy="128" r="58" fill="none" stroke="currentColor" stroke-opacity=".3" stroke-width="3" stroke-dasharray="7 9" stroke-linecap="round"/>
    <g stroke="#7d8ea8" stroke-width="9" stroke-linecap="round" fill="none">
      <path d="M96 150 L184 92"/><path d="M96 150 L178 176"/><path d="M96 150 L74 64"/>
    </g>
    <circle cx="96" cy="150" r="26" fill="#60a5fa"/>
    <circle cx="184" cy="92" r="18" fill="#34d399"/>
    <circle cx="178" cy="176" r="16" fill="#fbbf24"/>
    <circle cx="74" cy="64" r="13" fill="#f0abfc"/>
  </svg>`;

  const head = document.querySelector('header.topbar[data-page]');
  const page = head ? head.dataset.page : '';
  Kit.header({
    name: 'Akvarelo',
    logo: LOGO,
    pages: [['graph', './', 'Graph']],
    settings: 'inventory.html',
    themeKey: 'akvarelo:theme',
    ownTheme: page === 'graph',
    health: 'api/health',
  });
  if (page === 'settings') {
    const t = document.getElementById('btn-settings');
    if (t) t.classList.add('on');
  }

  // Version tag: in the graph area on the graph page (the flow table bar
  // takes the bottom of the window there), else in the window corner.
  if (page === 'graph') {
    document.addEventListener('DOMContentLoaded', () => {
      const ver = document.getElementById('mode-line');
      const spot = document.querySelector('.canvas');
      if (ver && spot) { ver.classList.add('in-canvas'); spot.appendChild(ver); }
    });
  }
})();
