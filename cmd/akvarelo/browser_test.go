package main

import (
	"testing"

	"github.com/akvarelo/webkit/browsertest"
)

// The program on its own, with demo data.
func TestPages(t *testing.T) {
	b := browsertest.Open(t)
	url := browsertest.Start(t, "-demo", "-listen=ADDR", "-networks=networks.yaml", "-exporters=exporters.yaml")
	browsertest.Check(t, b, url, "/inventory.html#networks", "/inventory.html#undocumented", "/inventory.html#devices", "/inventory.html#exporters")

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
