package gitlab

import (
	"net/url"
	"slices"
	"strings"

	"github.com/IZZY-Agency/sitboard/internal/model"
)

// GitLabCom is the one GitLab host recognised by name; whether it, or any
// other host, may be asked about is Provider.Known's answer: only a host glab
// is logged in to.
const GitLabCom = model.GitLabCom

// ValidHost reports whether h is a lowercase DNS name with at least one dot
// and no port, user or path: the only form passed to glab's --hostname.
func ValidHost(h string) bool { return model.ValidGitLabHost(h) }

// ValidPath reports whether p is a GitLab project path: model.ValidGitLabPath.
func ValidPath(p string) bool { return model.ValidGitLabPath(p) }

// ParseRemote returns the host and project path of a git remote URL, or
// ok=false when the URL is not one this adapter can name a project from. It
// says nothing about whether the host is GitLab: that is Provider.Known.
//
// Accepted: scp-like "user@host:path(.git)", and ssh, https, http or git URLs
// "scheme://[user@]host[:port]/path(.git)". An https or http address is a
// web one: its port stays on the host ("host:8443", model.ValidGitLabSite)
// and its path is as the web addresses carry it, a GitLab subfolder
// included. An ssh, git or scp-like address is not (bare): its port is the
// git one and is dropped, and its path never has the subfolder in front
// (the core puts it there, as it knows glab's setting for the host).
func ParseRemote(raw string) (host, path string, bare, ok bool) {
	host, path, bare, _, ok = parseRemote(raw, ValidPath)
	return host, path, bare, ok
}

// PlainRemote reports whether raw is a plain http address of a project
// (ParseRemote accepts it): its web address could be another instance's
// than the https one Leftovers would ask, so Leftovers never asks about it
// and shows the clone as not checked.
func PlainRemote(raw string) bool {
	_, _, _, scheme, ok := parseRemote(raw, ValidPath)
	return ok && scheme == "http"
}

// OverDeepRemote reports whether raw names a project only by a path whose
// segments are each a valid one but too many or too long together for
// ValidPath, so that the clone is shown as not checked instead of being
// left out. host is the address's host, as ParseRemote would give it.
func OverDeepRemote(raw string) (host string, ok bool) {
	if _, _, _, _, named := parseRemote(raw, ValidPath); named {
		return "", false
	}
	host, _, _, _, ok = parseRemote(raw, func(p string) bool {
		segs := strings.Split(p, "/")
		return len(segs) >= 2 && !slices.ContainsFunc(segs, func(s string) bool { return !ValidPath("g/" + s) })
	})
	return host, ok
}

// parseRemote is ParseRemote with the path rule given, and the URL's scheme
// ("" for an scp-like address).
func parseRemote(raw string, validPath func(string) bool) (host, path string, bare bool, scheme string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return "", "", false, "", false
	}
	if !strings.Contains(raw, "://") {
		// scp-like: [user@]host:path, where the host part has no "/".
		before, after, found := strings.Cut(raw, ":")
		if !found || strings.Contains(before, "/") {
			return "", "", false, "", false
		}
		if i := strings.LastIndex(before, "@"); i >= 0 {
			before = before[i+1:]
		}
		host, path, bare = strings.ToLower(before), after, true
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
			return "", "", false, "", false
		}
		host, scheme = strings.ToLower(u.Hostname()), u.Scheme
		switch u.Scheme {
		case "ssh", "git":
			bare = true
		case "https", "http":
			if port := u.Port(); port != "" && (port != "443" || u.Scheme != "https") { // https's own port, written out, is no port
				if !model.ValidWebPort(port) {
					return "", "", false, "", false
				}
				host += ":" + port
			} else if strings.HasSuffix(u.Host, ":") {
				return "", "", false, "", false // "host:" with no port
			}
		default:
			return "", "", false, "", false
		}
		path = u.Path
	}
	path = strings.TrimPrefix(path, "/")
	path = strings.TrimSuffix(path, "/")
	path = strings.TrimSuffix(path, ".git")
	if !model.ValidGitLabSite(host) || !validPath(path) {
		return "", "", false, "", false
	}
	return host, path, bare, scheme, true
}

// PortedRemote reports whether raw is an ssh or git address of a project
// (ParseRemote accepts it) on a port other than its protocol's own (22,
// 9418). ParseRemote drops that port, so the instance GitLab answers for
// over https may not be the one it names: Leftovers never asks about it and
// shows the clone as not checked (#188 review 1: 2).
func PortedRemote(raw string) bool {
	_, _, _, scheme, ok := parseRemote(raw, ValidPath)
	if !ok || scheme != "ssh" && scheme != "git" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	own := map[string]string{"ssh": "22", "git": "9418"}[scheme]
	return u.Port() != "" && u.Port() != own
}
