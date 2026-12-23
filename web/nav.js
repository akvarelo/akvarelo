// nav.js: Akvarelo's header (see kit.js). The gear opens the settings
// (networks, devices, exporters).
(() => {
  'use strict';

  const head = document.querySelector('header.topbar[data-page]');
  const page = head ? head.dataset.page : '';
  Kit.header({
    name: 'Akvarelo',
    logo: 'akvarelo',
    pages: [['graph', './', 'Graph']],
    settings: 'inventory.html',
    health: 'api/health',
  });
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
