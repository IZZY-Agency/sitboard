package gitlab

import (
	"context"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/model"
)

// pinsSees is what the issue lister concludes from glab's config for host
// (hostIssues): whether its calls are pinned to a route (routed), and the
// https site pinned numbers may go to over it ("" for none; verifiedFor).
func pinsSees(p *Provider, host string) (reach string, routed bool) {
	r, err := p.readRoute(context.Background(), host)
	if err != nil || !r.pinnable() {
		return "", false
	}
	if r.proto != "https" {
		return "", true
	}
	return r.apiHost, true
}

// leftoversSees is what Leftovers concludes from glab's config for host,
// through a cold host check (host): the https site its calls may go to (""
// for none: Evidence asks only a valid site equal to the answer's api), and
// whether the route was left unread (apiUnread: no new login is declared
// against it).
func leftoversSees(t *testing.T, p *Provider, host string) (reach string, unread bool) {
	t.Helper()
	unchecked(p, host)
	approve(t, p, host)
	p.mu.Lock()
	h := p.hosts[host]
	p.mu.Unlock()
	if h.apiUnread || !model.ValidGitLabSite(h.api) {
		return "", h.apiUnread
	}
	return h.api, false
}

// glab's api_host and api_protocol decide where an authenticated call goes,
// its token with it: the issue lister's pins and Leftovers read them from
// one reader, and for every shape of glab's config they reach the same
// https site, or none (#189). Where they differed (api_host with https's
// own port written out, or in capitals) the stricter reading stands: no
// call. What each caller does besides is kept: the lister still pins its
// lists to a plain http route, and Leftovers keeps a plain http route whose
// api_host fails to read as read (no site), not unread.
func TestOneReaderForGlabsRoute(t *testing.T) {
	for name, c := range map[string]struct {
		apiHost, proto string
		sub            string
		fails          []string
		reach          string // the https site both may call; "" none
		routed         bool   // the lister pins its calls to the route
		unread         bool   // Leftovers learned nothing about the route
	}{
		"nothing set":            {proto: "https", reach: selfHosted, routed: true},
		"api_host with a port":   {apiHost: selfHosted + ":8443", proto: "https", reach: selfHosted + ":8443", routed: true},
		"api_host with :443":     {apiHost: selfHosted + ":443", proto: "https"},
		"api_host in capitals":   {apiHost: strings.ToUpper(selfHosted), proto: "https"},
		"api_protocol capitals":  {proto: "HTTPS"},
		"another api host":       {apiHost: "api.example.org", proto: "https", reach: "api.example.org", routed: true},
		"padded":                 {apiHost: " " + selfHosted + " ", proto: " https ", reach: selfHosted, routed: true},
		"api_protocol http":      {proto: "http", routed: true},
		"api_protocol empty":     {proto: ""},
		"api_protocol odd":       {proto: "ftp"},
		"a subfolder":            {proto: "https", sub: "gitlab", reach: selfHosted, routed: true},
		"a path in api_host":     {apiHost: selfHosted + "/gitlab", proto: "https"},
		"a scheme in api_host":   {apiHost: "https://" + selfHosted, proto: "https"},
		"api_host unread":        {proto: "https", fails: []string{"api_host"}, unread: true},
		"api_protocol unread":    {proto: "https", fails: []string{"api_protocol"}, unread: true},
		"both unread":            {proto: "https", fails: []string{"api_host", "api_protocol"}, unread: true},
		"http, api_host unread":  {proto: "http", fails: []string{"api_host"}},
		"odd, api_host unread":   {proto: "ftp", fails: []string{"api_host"}},
		"empty, api_host unread": {proto: "", fails: []string{"api_host"}},
	} {
		p, f, _ := newAdapter(t, Options{})
		f.setRoute(selfHosted, c.apiHost, c.proto)
		f.sub = map[string]string{selfHosted: c.sub}
		f.configFails = map[string]bool{}
		for _, k := range c.fails {
			f.configFails[k] = true
		}
		pins, routed := pinsSees(p, selfHosted)
		left, unread := leftoversSees(t, p, selfHosted)
		if pins != left {
			t.Errorf("%s: pins reach %q, Leftovers %q", name, pins, left)
		}
		if pins != c.reach || left != c.reach || routed != c.routed || unread != c.unread {
			t.Errorf("%s: pins %q routed %v, Leftovers %q unread %v; want %q routed %v unread %v", name, pins, routed, left, unread, c.reach, c.routed, c.unread)
		}
	}
}
