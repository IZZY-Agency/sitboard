package launch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/contract"
)

var exTicket = Ticket{
	Folder: "/home/dev/src/widgets", Tool: contract.StartClaude, Mode: contract.StartPlan,
	Worktree: true, Repo: "acme/widgets", Number: 34,
}

func newStore(t *testing.T) (Store, *time.Time) {
	t.Helper()
	now := time.Now().Truncate(time.Second) // files get the real clock as they are written
	// The links resolved, so a walk up from the store meets no link (macOS's
	// /var is one) before it reaches the root.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return Store{Dir: filepath.Join(home, "sitboard", "starts"), Home: home, Now: func() time.Time { return now }}, &now
}

// setAge dates the ticket file id as written age ago.
func setAge(t *testing.T, s Store, id string, age time.Duration) {
	t.Helper()
	at := s.Now().Add(-age)
	if err := os.Chtimes(filepath.Join(s.Dir, id), at, at); err != nil {
		t.Fatal(err)
	}
}

func TestTicketWrittenPrivateAndTakenOnce(t *testing.T) {
	s, _ := newStore(t)
	id, err := s.Write(exTicket)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(id) || len(id) != 32 {
		t.Fatalf("id %q: not 32 characters of the safe alphabet", id)
	}
	fi, err := os.Stat(s.Dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode %v, %v; want 0700", fi.Mode().Perm(), err)
	}
	fi, err = os.Stat(filepath.Join(s.Dir, id))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("ticket mode %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	setAge(t, s, id, 0)
	got, err := s.Take(id)
	if err != nil || got != exTicket {
		t.Fatalf("Take = %+v, %v; want %+v", got, err, exTicket)
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ticket still there after Take: %v", err)
	}
	if _, err := s.Take(id); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("second Take = %v; want ErrNoTicket", err)
	}
}

func TestTicketIDsDiffer(t *testing.T) {
	s, _ := newStore(t)
	a, _ := s.Write(exTicket)
	b, _ := s.Write(exTicket)
	if a == b {
		t.Fatalf("two tickets share the id %q", a)
	}
}

func TestTicketTooOldRefusedAndDeleted(t *testing.T) {
	s, _ := newStore(t)
	id, _ := s.Write(exTicket)
	setAge(t, s, id, MaxAge+time.Second)
	if _, err := s.Take(id); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("old Take = %v; want ErrNoTicket", err)
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old ticket left behind: %v", err)
	}
}

func TestTicketFromTheFutureRefused(t *testing.T) {
	s, _ := newStore(t)
	id, _ := s.Write(exTicket)
	setAge(t, s, id, -MaxAge-time.Second)
	if _, err := s.Take(id); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("future Take = %v; want ErrNoTicket", err)
	}
}

func TestWriteSweepsOldTickets(t *testing.T) {
	s, _ := newStore(t)
	old, _ := s.Write(exTicket)
	fresh, _ := s.Write(exTicket)
	setAge(t, s, old, MaxAge+time.Second)
	setAge(t, s, fresh, MaxAge-time.Second)
	if _, err := s.Write(exTicket); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, old)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old ticket not swept: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, fresh)); err != nil {
		t.Fatalf("fresh ticket swept: %v", err)
	}
}

func TestRemoveDeletesTheTicket(t *testing.T) {
	s, _ := newStore(t)
	id, _ := s.Write(exTicket)
	s.Remove(id)
	if _, err := os.Lstat(filepath.Join(s.Dir, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ticket left after Remove: %v", err)
	}
	victim := filepath.Join(filepath.Dir(s.Dir), "victim")
	if err := os.WriteFile(victim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.Remove("../victim") // not of the shape: nothing happens
	if _, err := os.Lstat(victim); err != nil {
		t.Fatalf("Remove reached outside the folder: %v", err)
	}
}

func TestTakeRefusesWhatIsNotOurs(t *testing.T) {
	cases := map[string]func(t *testing.T, s Store, id string){
		"a folder others can read": func(t *testing.T, s Store, _ string) {
			if err := os.Chmod(s.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"a ticket others can read": func(t *testing.T, s Store, id string) {
			if err := os.Chmod(filepath.Join(s.Dir, id), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a link in place of the ticket": func(t *testing.T, s Store, id string) {
			p := filepath.Join(s.Dir, id)
			other := filepath.Join(t.TempDir(), "other")
			data, _ := os.ReadFile(p)
			if err := os.WriteFile(other, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, p); err != nil {
				t.Fatal(err)
			}
		},
		"a link in place of the folder": func(t *testing.T, s Store, _ string) {
			moved := s.Dir + ".real"
			if err := os.Rename(s.Dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, s.Dir); err != nil {
				t.Fatal(err)
			}
		},
		"a ticket only its owner can read, not 0600": func(t *testing.T, s Store, id string) {
			if err := os.Chmod(filepath.Join(s.Dir, id), 0o400); err != nil {
				t.Fatal(err)
			}
		},
		// L3: a second name for the ticket could hand it out twice.
		"a hard link to the ticket": func(t *testing.T, s Store, id string) {
			if err := os.Link(filepath.Join(s.Dir, id), filepath.Join(s.Dir, "second-name")); err != nil {
				t.Fatal(err)
			}
		},
		// L17: a named pipe at a ticket's name must not hang the launcher.
		"a named pipe in place of the ticket": func(t *testing.T, s Store, id string) {
			p := filepath.Join(s.Dir, id)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"not a ticket": func(t *testing.T, s Store, id string) {
			if err := os.WriteFile(filepath.Join(s.Dir, id), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			id, err := s.Write(exTicket)
			if err != nil {
				t.Fatal(err)
			}
			setAge(t, s, id, 0)
			spoil(t, s, id)
			if got, err := s.Take(id); err == nil {
				t.Fatalf("Take = %+v; want a refusal", got)
			}
		})
	}
}

// L3: two launchers given the same ticket at once: exactly one gets it.
func TestTicketTakenByOneOfTwoAtOnce(t *testing.T) {
	s, _ := newStore(t)
	for range 300 {
		id, err := s.Write(exTicket)
		if err != nil {
			t.Fatal(err)
		}
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 2 {
			wg.Go(func() {
				<-start
				if _, err := s.Take(id); err == nil {
					wins.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		if n := wins.Load(); n != 1 {
			t.Fatalf("%d launchers got the ticket; want exactly 1", n)
		}
	}
}

// L3: a ticket whose removal fails is refused, and stays spent.
func TestTicketNotRemovedIsRefused(t *testing.T) {
	s, _ := newStore(t)
	id, err := s.Write(exTicket)
	if err != nil {
		t.Fatal(err)
	}
	s.remove = func(string) error { return os.ErrPermission }
	if got, err := s.Take(id); err == nil {
		t.Fatalf("Take = %+v; want a refusal when the ticket cannot be removed", got)
	}
	s.remove = nil
	if got, err := s.Take(id); err == nil {
		t.Fatalf("second Take = %+v; want a refusal", got)
	}
}

// L5: every folder from the store up to and including the home folder must
// be this user's (or root's) and closed to writes by others, or another
// account could swap one: no ticket is written, none is taken.
func TestStoreRefusesFoldersOthersCanChange(t *testing.T) {
	cases := map[string]func(t *testing.T, s *Store){
		"a folder above the store others can write": func(t *testing.T, s *Store) {
			if err := os.Chmod(filepath.Dir(s.Dir), 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"a home folder its group can write": func(t *testing.T, s *Store) {
			if err := os.Chmod(s.Home, 0o770); err != nil {
				t.Fatal(err)
			}
		},
		"a link above the store": func(t *testing.T, s *Store) {
			parent := filepath.Dir(s.Dir)
			if err := os.Rename(parent, parent+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(parent+".real", parent); err != nil {
				t.Fatal(err)
			}
		},
		"a store outside the home folder": func(t *testing.T, s *Store) { s.Home = filepath.Join(s.Home, "elsewhere") },
		"no home folder":                  func(t *testing.T, s *Store) { s.Home = "" },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			id, err := s.Write(exTicket)
			if err != nil {
				t.Fatal(err)
			}
			spoil(t, &s)
			if got, err := s.Take(id); err == nil {
				t.Fatalf("Take = %+v; want a refusal", got)
			}
			if _, err := s.Write(exTicket); !errors.Is(err, ErrUnsafe) {
				t.Fatalf("Write: %v; want ErrUnsafe", err)
			}
		})
	}
}

// The home folder itself may be a link (as /home is on some systems): the
// store under it is used.
func TestStoreUnderAHomeFolderThatIsALink(t *testing.T) {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	s := Store{Dir: filepath.Join(home, "sitboard", "starts"), Home: home, Now: time.Now}
	id, err := s.Write(exTicket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(id); err != nil {
		t.Fatal(err)
	}
}

func TestTakeRefusesAnIDOfAnotherShape(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []string{"", "../x", strings.Repeat("A", 32), strings.Repeat("a", 31), strings.Repeat("g", 32)} {
		if _, err := s.Take(id); !errors.Is(err, ErrNoTicket) {
			t.Fatalf("Take(%q) = %v; want ErrNoTicket", id, err)
		}
	}
}

func TestWriteRefusesAFolderOthersCanRead(t *testing.T) {
	s, _ := newStore(t)
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(exTicket); err == nil {
		t.Fatal("Write into a folder others can read: want a refusal")
	}
}

// L7: the tickets folder comes from the home folder alone, never from an
// XDG variable, which the server and a terminal's launcher may see apart.
func TestDirIsUnderTheHomeFolder(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/home/dev/st")
	for goos, want := range map[string]string{
		"darwin": "/home/dev/Library/Application Support/sitboard/starts",
		"linux":  "/home/dev/.local/state/sitboard/starts",
	} {
		if got := Dir("/home/dev", goos); got != want {
			t.Errorf("Dir(%s) = %q; want %q", goos, got, want)
		}
	}
}

func TestCommandHoldsOnlyTheBinarySubcommandAndTicket(t *testing.T) {
	id := strings.Repeat("a1", 16)
	got, err := Command("/opt/sitboard/bin/sitboard", id)
	if err != nil || strings.Join(got, "|") != "/opt/sitboard/bin/sitboard|start|"+id {
		t.Fatalf("Command = %q, %v", got, err)
	}
	for _, bin := range []string{"", "sitboard", "/opt/it's/sitboard", `/opt/a\b/sitboard`, "/opt/a\nb/sitboard", "/opt/../sitboard", "/opt/é/sitboard", `/opt/"x"/sitboard`, "/opt/$x/sitboard"} {
		if _, err := Command(bin, id); err == nil {
			t.Errorf("Command(%q): want a refusal", bin)
		}
	}
	if _, err := Command("/opt/sitboard", "../x"); err == nil {
		t.Error("Command with an id of another shape: want a refusal")
	}
}

// timers stands in for the store's AfterFunc: it keeps what was scheduled,
// and the test fires it.
type timers struct {
	mu   sync.Mutex
	at   []time.Duration
	fire []func()
}

func (tm *timers) after(d time.Duration, f func()) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.at, tm.fire = append(tm.at, d), append(tm.fire, f)
}

func gone(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err != nil
}

// L16: a ticket the server wrote is removed when it expires, whether or not
// a launcher ever comes for it.
func TestExpireRemovesTheTicketWhenItsTimeIsUp(t *testing.T) {
	s, _ := newStore(t)
	tm := &timers{}
	s.AfterFunc = tm.after
	id, err := s.Write(exTicket)
	if err != nil {
		t.Fatal(err)
	}
	s.Expire(id)
	s.Expire("../victim") // not of the shape: nothing is scheduled
	if len(tm.at) != 1 || tm.at[0] != MaxAge {
		t.Fatalf("scheduled %v; want one removal after %v", tm.at, MaxAge)
	}
	if gone(t, filepath.Join(s.Dir, id)) {
		t.Fatal("the ticket went before its time")
	}
	tm.fire[0]()
	if !gone(t, filepath.Join(s.Dir, id)) {
		t.Fatal("the ticket is still there after its time")
	}
}

// The removal at expiry looks at the store again: one another account could
// change by then is left alone.
func TestExpireLeavesAStoreOthersCanChange(t *testing.T) {
	s, _ := newStore(t)
	tm := &timers{}
	s.AfterFunc = tm.after
	id, err := s.Write(exTicket)
	if err != nil {
		t.Fatal(err)
	}
	s.Expire(id)
	if err := os.Chmod(filepath.Dir(s.Dir), 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(s.Dir), 0o700) })
	tm.fire[0]()
	if gone(t, filepath.Join(s.Dir, id)) {
		t.Fatal("a ticket was removed through a store others can change")
	}
}

// L16: the server sweeps the store when it starts: old tickets and claimed
// leftovers go, a fresh ticket goes when it expires, and nothing of another
// shape is touched.
func TestSweepAtStartRemovesOnlyTicketsAndExpiresFreshOnes(t *testing.T) {
	s, _ := newStore(t)
	tm := &timers{}
	s.AfterFunc = tm.after
	old, _ := s.Write(exTicket)
	fresh, _ := s.Write(exTicket)
	claimed, _ := s.Write(exTicket)
	if err := os.Rename(filepath.Join(s.Dir, claimed), filepath.Join(s.Dir, claimed+".taken")); err != nil {
		t.Fatal(err)
	}
	others := []string{"notes.txt", strings.Repeat("a", 31), strings.Repeat("A", 32), old + ".tmp", old + ".taken.x"}
	for _, n := range others {
		if err := os.WriteFile(filepath.Join(s.Dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range append([]string{old, claimed + ".taken"}, others...) {
		setAge(t, s, n, MaxAge+time.Second)
	}
	setAge(t, s, fresh, MaxAge-30*time.Second)
	s.Sweep()
	for _, n := range []string{old, claimed + ".taken"} {
		if !gone(t, filepath.Join(s.Dir, n)) {
			t.Errorf("%s not swept", n)
		}
	}
	for _, n := range append([]string{fresh}, others...) {
		if gone(t, filepath.Join(s.Dir, n)) {
			t.Errorf("%s swept", n)
		}
	}
	if len(tm.at) != 1 || tm.at[0] != 30*time.Second {
		t.Fatalf("scheduled %v; want the fresh ticket removed in 30s", tm.at)
	}
	tm.fire[0]()
	if !gone(t, filepath.Join(s.Dir, fresh)) {
		t.Fatal("the fresh ticket is still there after its time")
	}
}

func TestSweepLeavesAStoreOthersCanChange(t *testing.T) {
	s, _ := newStore(t)
	tm := &timers{}
	s.AfterFunc = tm.after
	old, _ := s.Write(exTicket)
	setAge(t, s, old, MaxAge+time.Second)
	if err := os.Chmod(filepath.Dir(s.Dir), 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(s.Dir), 0o700) })
	s.Sweep()
	if gone(t, filepath.Join(s.Dir, old)) || len(tm.at) != 0 {
		t.Fatalf("a store others can change was swept (%v scheduled)", tm.at)
	}
}

// Writing sweeps claimed leftovers too.
func TestWriteSweepsClaimedLeftovers(t *testing.T) {
	s, _ := newStore(t)
	claimed, _ := s.Write(exTicket)
	if err := os.Rename(filepath.Join(s.Dir, claimed), filepath.Join(s.Dir, claimed+".taken")); err != nil {
		t.Fatal(err)
	}
	setAge(t, s, claimed+".taken", MaxAge+time.Second)
	if _, err := s.Write(exTicket); err != nil {
		t.Fatal(err)
	}
	if !gone(t, filepath.Join(s.Dir, claimed+".taken")) {
		t.Fatal("old claimed leftover not swept")
	}
}

// L18: a folder name that holds a control character, a format character
// (the bidirectional marks and isolates among them) or bytes that are not
// UTF-8 cannot be shown on a terminal as it is.
func TestShowableFolder(t *testing.T) {
	for _, ok := range []string{"/home/dev/src/widgets", "/home/dev/café", "/home/dev/my widgets", "/home/dev/日本"} {
		if !Showable(ok) {
			t.Errorf("Showable(%q) = false", ok)
		}
	}
	bad := []string{"\x1b[2J", "\t", "\n", "\r", "\x00", "\x7f", "\u0085", "\u009b", "\u200b", "\u200e", "\u200f",
		"\u202a", "\u202b", "\u202c", "\u202d", "\u202e", "\u2066", "\u2067", "\u2068", "\u2069", "\u061c", "\ufeff", "\xff", "\xe2\x80"}
	for _, b := range bad {
		if f := "/home/dev/a" + b + "b"; Showable(f) {
			t.Errorf("Showable(%q) = true", f)
		}
	}
}

// L18: no ticket is written for a folder that cannot be shown.
func TestWriteRefusesAFolderThatCannotBeShown(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Write(withFolder(exTicket, "/home/dev/gnp\u202eexe.sh")); !errors.Is(err, ErrUnshowable) {
		t.Fatalf("Write: %v; want ErrUnshowable", err)
	}
	if entries, _ := os.ReadDir(s.Dir); len(entries) != 0 {
		t.Fatalf("%d tickets written", len(entries))
	}
}

// N5: the ticket's whole mode must be 0600: setuid, setgid or sticky bits
// make it another file than the one Write made.
func TestTakeRefusesATicketWithSpecialModeBits(t *testing.T) {
	for _, mode := range []os.FileMode{0o600 | os.ModeSetuid, 0o600 | os.ModeSetgid, 0o600 | os.ModeSticky} {
		s, _ := newStore(t)
		id, err := s.Write(exTicket)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(s.Dir, id)
		if err := os.Chmod(p, mode); err != nil {
			t.Logf("%v: cannot be set here: %v", mode, err)
			continue
		}
		if fi, err := os.Stat(p); err != nil || fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 {
			t.Logf("%v: not kept by this system", mode)
			continue
		}
		if got, err := s.Take(id); err == nil {
			t.Errorf("%v: Take = %+v; want a refusal", mode, got)
		}
	}
}
