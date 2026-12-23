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
	p.NoErrors()
}
