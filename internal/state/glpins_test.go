package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A GitLab pin key keeps the site and the mount apart from the path under
// the mount (#182): "<site>/<mount>" ("<site>/" for none) where a 0.6.0 key had
// the site alone and the mount inside the path. Both spellings are what
// 0.6.0's ParsePinKey (unchanged here) reads, so 0.6.0 opens a file holding
// either; SplitGitLabPinHost tells them apart.
func TestGitLabPinHostKeepsTheMountApart(t *testing.T) {
	for _, c := range []struct {
		host, site, mount string
		legacy            bool
	}{
		{"gitlab.example.com:8443/tools", "gitlab.example.com:8443", "tools", false},
		{"gitlab.example.com/apps/GitLab", "gitlab.example.com", "apps/GitLab", false},
		{"gitlab.com/", "gitlab.com", "", false},
		{"gitlab.com", "gitlab.com", "", true},
	} {
		site, mount, legacy := SplitGitLabPinHost(c.host)
		if site != c.site || mount != c.mount || legacy != c.legacy {
			t.Errorf("%q: %q %q %v", c.host, site, mount, legacy)
		}
		if !legacy {
			if got := GitLabPinHost(site, mount); got != c.host {
				t.Errorf("GitLabPinHost(%q, %q) = %q", site, mount, got)
			}
		}
		key := PinKey("gitlab", c.host, "group/app", 5)
		if forge, host, path, n, ok := ParsePinKey(key); !ok || forge != "gitlab" || host != c.host || path != "group/app" || n != 5 {
			t.Errorf("%q does not parse back: %q %q %q %d %v", key, forge, host, path, n, ok)
		}
	}
	// A mounted pin and the root project of the same full path are two pins.
	if PinKey("gitlab", GitLabPinHost("gitlab.example.com", "tools"), "group/app", 5) ==
		PinKey("gitlab", GitLabPinHost("gitlab.example.com", ""), "tools/group/app", 5) {
		t.Fatal("a pin under a mount and a root project of the same path share a key")
	}
}

// RekeyPins moves each pin to its new key in one write, with its time; a pin
// moved onto one pinned already keeps the earlier time; a key not pinned
// moves nothing, and nothing to move writes nothing. The file stays version
// 4, the one 0.6.0 opens.
func TestRekeyPinsMovesAPinToItsNewKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	site := "gitlab.example.com:8443"
	legacy5 := PinKey("gitlab", site, "tools/group/app", 5)
	legacy6 := PinKey("gitlab", site, "tools/group/app", 6)
	bound5 := PinKey("gitlab", GitLabPinHost(site, "tools"), "group/app", 5)
	bound6 := PinKey("gitlab", GitLabPinHost(site, "tools"), "group/app", 6)
	mustWriteFile(t, file, []byte(`{"version":4,"seen":{},"pins":{"`+legacy5+`":"2026-11-17T10:00:00Z","`+
		legacy6+`":"2026-11-17T12:00:00Z","`+bound6+`":"2026-11-17T11:00:00Z","`+pinA+`":"2026-11-17T10:00:00Z"}}`))
	s, err := OpenAt(file, atT0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RekeyPins(map[string]string{legacy5: bound5, legacy6: bound6, PinKey("gitlab", site, "x/y", 1): PinKey("gitlab", site+"/", "x/y", 1)}); err != nil {
		t.Fatal(err)
	}
	check := func(s Store) {
		t.Helper()
		got := s.Pins()
		if len(got) != 3 || !got[bound5].Equal(t0) || !got[bound6].Equal(t0.Add(time.Hour)) || !got[pinA].Equal(t0) {
			t.Fatalf("pins %v", got)
		}
	}
	check(s)
	r, err := OpenAt(file, atT0)
	if err != nil {
		t.Fatal(err)
	}
	check(r)
	if v := versionOnDisk(t, file); v != 4 {
		t.Fatalf("version %d, want 4", v)
	}
	before, _ := os.Stat(file)
	if err := r.RekeyPins(map[string]string{legacy5: bound5, bound6: bound6}); err != nil { // moved already; onto itself
		t.Fatal(err)
	}
	if after, _ := os.Stat(file); !sameFile(before, after) {
		t.Error("nothing to move wrote the file")
	}
	if err := r.RekeyPins(map[string]string{bound5: "not a key"}); err == nil {
		t.Fatal("a new key not in PinKey's form was taken")
	}
	check(r)
}
