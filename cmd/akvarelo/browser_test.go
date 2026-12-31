package main

import (
	"testing"

	"github.com/akvarelo/webkit/browsertest"
)

// The program on its own, with demo data.
func TestPages(t *testing.T) {
	b := browsertest.Open(t)
	url := browsertest.Start(t, "-demo", "-listen=ADDR", "-networks=networks.yaml", "-exporters=exporters.yaml")
	browsertest.Check(t, b, url, "/inventory.html#networks", "/inventory.html#undocumented", "/inventory.html#devices", "/inventory.html#services", "/inventory.html#exporters")

	p := b.Page(t, 1500, 900)
	p.Go(url + "/")
	p.Wait("document.querySelector('[data-icon] svg.icon')")
	p.Wait("document.getElementById('btn-apps').hidden && document.getElementById('btn-logout').hidden") // no launcher, no logout
	for _, theme := range []string{"light", "dark"} {
		p.Theme(theme)
		p.Looks()
	}
	p.Click("#btn-new") // a new diagram
	p.Wait("document.querySelector('#tabs .dg-tab')")

	// a device on it, with its address and network: on screen and as Mermaid
	p.Wait("document.querySelectorAll('#objects option').length > 5")
	p.Eval(`(() => {
		const dev = [...document.querySelectorAll('#objects option')].find((o) => /^[a-z][^·]* · \d+\.\d+\.\d+\.\d+( ·|$)/i.test(o.label));
		const i = document.getElementById('start-input');
		i.value = dev.value;
		i.dispatchEvent(new Event('change'));
	})()`, nil)
	p.Wait("dg.cy().nodes('.member').length == 1")
	p.Wait("/^.+\\n\\d+\\.\\d+\\.\\d+\\.\\d+\\n.+$/.test(dg.cy().nodes('.member')[0].data('shown'))")
	p.Click("#btn-mermaid")
	p.Wait("/subgraph .*\\n.*<br>\\d+\\.\\d+\\.\\d+\\.\\d+\"/.test(document.getElementById('mm-text').value) && document.querySelector('#mm-out svg')")
	p.Click("#mm-ips")
	p.Click("#mm-nets")
	p.Wait("!/<br>|subgraph/.test(document.getElementById('mm-text').value)")
	p.Wait("!dg.cy().nodes('.member')[0].data('shown').includes('\\n')")
	p.NoErrors()
}

// A port named in the settings has that name everywhere, and a diagram that
// had picked it as a high port keeps it.
func TestDeviceServices(t *testing.T) {
	b := browsertest.Open(t)
	url := browsertest.Start(t, "-demo", "-listen=ADDR", "-networks=networks.yaml", "-exporters=exporters.yaml")
	p := b.Page(t, 1500, 900)
	p.Go(url + "/")
	// once it is up, the page saves its own view; what is written before that is lost
	p.Wait("document.getElementById('dg-status').textContent.includes('device pairs') && document.getElementById('dg-spinner').hidden")
	p.Eval(`fetch('api/diagrams/d1', {method: 'PUT', body: JSON.stringify({name: 'sql', data: {id: 'd1', name: 'sql',
		members: ['grp:Clients-Workshop', 'dev:10.20.10.25'], ports: {'dev:10.20.10.25>grp:Clients-Workshop': ['tcp/0']}}})}).then((r) => r.status)`, nil)
	const picked = "[...dg.view().links.get('grp:Clients-Workshop>dev:10.20.10.25')?.ports.values() || []].filter((p) => p.included).map((p) => p.label).join()"
	p.Eval("localStorage.setItem('akvarelo:dg-ui', JSON.stringify({active: 'd1', view: 'diagram'}))", nil)

	p.Go(url + "/inventory.html#services")
	p.Wait("document.querySelector('[data-sadd]')")
	p.Click("[data-sadd]")
	p.Wait("document.querySelector('#svc-body [data-k=name]').value === 'MSSQL'")
	p.Click("#svc-save")
	p.Wait("document.getElementById('svc-info').textContent === 'Saved.' && !document.querySelector('[data-sadd]') && document.querySelector('#svc-body').textContent.includes('sql01')")
	p.Looks()

	p.Go(url + "/")
	p.Wait(picked + " === 'TCP/50421 MSSQL'")
	p.Wait(`fetch('api/flows?by=device&limit=5000&port=MSSQL').then((r) => r.json()).then((t) =>
		['1433', '50421'].every((n) => t.rows.some((r) => r.port == n)) && t.rows.every((r) => r.service === 'MSSQL'))`)
	p.Wait(`fetch('api/flows.csv?by=device&filter=' + encodeURIComponent('Service = "tcp/high"')).then((r) => r.text()).then((t) => t.trim().split('\n').length === 1)`)

	// unpicked stays unpicked
	p.Eval("dg.store.tabs[0].ports = {'grp:Clients-Workshop>dev:10.20.10.25': ['tcp/1433'], 'dev:10.20.10.25>grp:Clients-Workshop': ['tcp/0']}; document.getElementById('dg-window').dispatchEvent(new Event('change'))", nil)
	p.Wait("document.getElementById('dg-spinner').hidden && " + picked + " === ''")
	p.NoErrors()
}

// A picked line is all that stays bright, and all the table lists; providers
// are nodes of their own.
func TestOneConnection(t *testing.T) {
	b := browsertest.Open(t)
	url := browsertest.Start(t, "-demo", "-listen=ADDR", "-networks=networks.yaml", "-exporters=exporters.yaml")
	p := b.Page(t, 1500, 900)
	p.Go(url + "/")
	p.Wait("cyInstance.edges().length > 5 && document.getElementById('spinner').hidden")
	p.Eval("void cyInstance.edges()[0].select()", nil)
	p.Wait("cyInstance.edges().not('.faded').length === 1 && !cyInstance.edges()[0].source().hasClass('faded')")
	p.Click("#btn-table")
	p.Wait("!document.getElementById('table-scope').hidden")
	const rows = "[...document.querySelectorAll('#flows tbody tr.data')]"
	p.Wait(rows + `.length > 0 && fetch('api/flows?by=device&limit=5000').then((r) => r.json()).then((t) =>
		t.rows.length > ` + rows + `.length)`)
	p.Click("#table-scope")
	p.Wait("cyInstance.elements('.faded').length === 0 && document.getElementById('table-scope').hidden")
	p.NoErrors()
}
