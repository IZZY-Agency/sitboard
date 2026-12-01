// Package launch is the start launcher (#34): the server writes a ticket
// for a start that works once, and a NEW terminal session is created running
// `sitboard start <ticket>`. The launcher reads the ticket, shows the start
// command and runs it only on a plain Enter. Nothing is typed into any
// session.
//
// The session's command line holds only the binary's absolute path, the
// subcommand and the ticket's random id: no repository, issue number, prompt
// or folder. Those stay in the ticket file, 0600 in a 0700 folder of
// sitboard's own on this machine. A session that opens on another machine
// (an agterm window attached to another host) receives a path and a random
// id, and finds no ticket there.
package launch

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/IZZY-Agency/sitboard/internal/contract"
)

// Ticket is what a start hands the launcher.
type Ticket struct {
	Folder   string             `json:"folder"`
	Tool     contract.StartTool `json:"tool"`
	Mode     contract.StartMode `json:"mode"`
	Worktree bool               `json:"worktree"`
	Repo     string             `json:"repo"`
	Number   int                `json:"number"`
}

// MaxAge is how long a ticket stays good: the launcher runs as the session
// is created, within a moment. Older tickets are refused and swept.
const MaxAge = 2 * time.Minute

// maxTicket caps a ticket file; one is well under it.
const maxTicket = 4096

// Subcommand is the binary's subcommand that runs the launcher.
const Subcommand = "start"

// ErrNoTicket: no good ticket of that id (gone, used, too old, of another
// shape, or not private to this user).
var ErrNoTicket = errors.New("no such start ticket")

// ErrUnsafe: a folder or binary path sitboard cannot use safely.
var ErrUnsafe = errors.New("not a safe path for a start")

// ErrUnshowable: a folder whose name cannot be shown on a terminal as it is.
var ErrUnshowable = errors.New("the folder's name cannot be shown safely")

// Showable says whether folder can be printed on a terminal as it is: UTF-8
// with no control character (which a terminal acts on) and no format
// character (the bidirectional marks, embeddings and isolates among them,
// which reorder or hide what is shown).
func Showable(folder string) bool {
	if !utf8.ValidString(folder) {
		return false
	}
	for _, r := range folder {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

var idRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// entryRe: the names a ticket has in the store, written or claimed.
var entryRe = regexp.MustCompile(`^[0-9a-f]{32}(\.taken)?$`)

// ValidID says whether id is of a ticket's shape: 32 lowercase hex digits.
func ValidID(id string) bool { return idRe.MatchString(id) }

// Dir is the tickets folder under the account's home folder home: on macOS
// Library/Application Support/sitboard/starts, elsewhere
// .local/state/sitboard/starts. No variable (HOME, XDG_STATE_HOME) moves it:
// the server and the launcher a terminal runs, each with its own
// environment, must find the same folder, and the command line names none.
func Dir(home, goos string) string {
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "sitboard", "starts")
	}
	return filepath.Join(home, ".local", "state", "sitboard", "starts")
}

// Store keeps tickets in Dir.
type Store struct {
	Dir string
	// Home is the account's home folder: every folder from Dir up to it must
	// be this user's or root's and closed to writes by group and others.
	Home string
	Now  func() time.Time
	// AfterFunc runs f after d (nil: time.AfterFunc): a ticket's removal
	// when it expires.
	AfterFunc func(d time.Duration, f func())
	// remove deletes a file (nil: os.Remove); tests make it fail.
	remove func(string) error
}

// Write writes t as a new ticket, 0600, and returns its id. It makes the
// folder 0700 when missing, refuses one that is a link, not ours or open to
// others, and sweeps tickets older than MaxAge first. A folder whose name
// cannot be shown as it is gets no ticket (ErrUnshowable).
func (s Store) Write(t Ticket) (string, error) {
	if !Showable(t.Folder) {
		return "", ErrUnshowable
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	if err := s.safe(); err != nil {
		return "", err
	}
	s.sweep(false)
	data, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand.Read never fails on supported platforms
	id := hex.EncodeToString(b)
	p := filepath.Join(s.Dir, id)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(p)
		return "", werr
	}
	return id, nil
}

// Remove deletes the ticket id, if there; an id of another shape is ignored.
func (s Store) Remove(id string) {
	if ValidID(id) {
		_ = os.Remove(filepath.Join(s.Dir, id))
	}
}

// takenSuffix marks a ticket a launcher has claimed (renamed) to read it.
const takenSuffix = ".taken"

// Take claims the ticket id, reads it and deletes it before anything else is
// done with it: it works once. The claim is an atomic rename, so of two
// launchers given the same id only one gets it. It refuses (ErrNoTicket) an
// id of another shape, a ticket missing or already claimed, one that is not
// a regular file of this user's with mode 0600 and a single name, one older
// than MaxAge or dated ahead by more, one in a folder that is not ours and
// private, and one it cannot delete. A refused ticket is spent too.
func (s Store) Take(id string) (Ticket, error) {
	if !ValidID(id) || s.safe() != nil {
		return Ticket{}, ErrNoTicket
	}
	claimed := filepath.Join(s.Dir, id+takenSuffix)
	if os.Rename(filepath.Join(s.Dir, id), claimed) != nil {
		return Ticket{}, ErrNoTicket
	}
	t, err := s.read(claimed)
	if rerr := s.rm(claimed); err == nil && rerr != nil {
		err = rerr
	}
	if err != nil {
		return Ticket{}, ErrNoTicket
	}
	return t, nil
}

// read reads the claimed ticket at p without following a link or blocking on
// a named pipe, and checks what it is: its whole mode, special bits
// included, must be 0600.
func (s Store) read(p string) (Ticket, error) {
	var t Ticket
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return t, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return t, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || !fi.Mode().IsRegular() || int(st.Uid) != os.Getuid() || fi.Mode() != 0o600 || st.Nlink != 1 {
		return t, ErrNoTicket
	}
	if age := s.Now().Sub(fi.ModTime()); age > MaxAge || age < -MaxAge {
		return t, ErrNoTicket
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTicket+1))
	if err != nil || len(data) > maxTicket || json.Unmarshal(data, &t) != nil {
		return Ticket{}, ErrNoTicket
	}
	return t, nil
}

// rm deletes p with the store's remove.
func (s Store) rm(p string) error {
	if s.remove != nil {
		return s.remove(p)
	}
	return os.Remove(p)
}

// Expire removes the ticket id when it expires, MaxAge from now, if the
// store is still safe then: a ticket no launcher comes for (a session that
// opened elsewhere, or never) does not stay on disk.
func (s Store) Expire(id string) {
	if ValidID(id) {
		s.expire(id, MaxAge)
	}
}

// expire removes the entry name of the store after d, if the store is
// still safe then.
func (s Store) expire(name string, d time.Duration) {
	after := s.AfterFunc
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(d, func() {
		if s.safe() == nil {
			_ = os.Remove(filepath.Join(s.Dir, name))
		}
	})
}

// Sweep is the server's sweep when it starts, in a store that is safe
// (otherwise it touches nothing): tickets and claimed leftovers older than
// MaxAge are removed, younger ones when they expire. Nothing of another
// name is touched.
func (s Store) Sweep() {
	if s.safe() == nil {
		s.sweep(true)
	}
}

// sweep deletes tickets and claimed leftovers older than MaxAge; with
// later, it has the younger ones removed when they expire.
func (s Store) sweep(later bool) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	now := s.Now()
	for _, e := range entries {
		if !entryRe.MatchString(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		switch age := now.Sub(fi.ModTime()); {
		case age > MaxAge:
			_ = os.Remove(filepath.Join(s.Dir, e.Name()))
		case later:
			s.expire(e.Name(), MaxAge-age)
		}
	}
}

// safe refuses a store another account could change (ErrUnsafe): the
// tickets folder must be ours and private, and every folder from it up to
// and including the home folder must be a folder, not a link, owned by this
// user or root, and closed to writes by group and others. A store not under
// the home folder is refused.
func (s Store) safe() error {
	if err := ownFolder(s.Dir); err != nil {
		return err
	}
	for p := filepath.Dir(s.Dir); ; p = filepath.Dir(p) {
		stat := os.Lstat
		if p == s.Home {
			stat = os.Stat // the home folder itself may be a link to it
		}
		fi, err := stat(p)
		if err != nil {
			return ErrUnsafe
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || !fi.IsDir() || int(st.Uid) != os.Getuid() && st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 {
			return ErrUnsafe
		}
		if p == s.Home {
			return nil
		}
		if p == filepath.Dir(p) {
			return ErrUnsafe // the root, with no home folder on the way
		}
	}
}

// ownFolder refuses a tickets folder that is a link, not a folder, not ours
// or open to others.
func ownFolder(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || !private(fi) || fi.Mode().Perm()&0o077 != 0 {
		return ErrUnsafe
	}
	return nil
}

// private says whether fi is a regular file or a folder owned by this user.
func private(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return false
	}
	return fi.Mode().IsRegular() || fi.IsDir()
}

// binRe: the characters a binary's path may hold to go on a session's
// command line, single-quoted, with no escape in any parser that reads it.
var binRe = regexp.MustCompile(`^/[A-Za-z0-9 ._+@,:~/-]*$`)

// Command is the session's command: the binary's absolute path, the
// subcommand and the ticket id, nothing else. It refuses a path that is not
// absolute and clean or holds anything but letters, digits, space and
// ._+@,:~/- (a quote, a backslash, a $ or a non-ASCII letter would need an
// escape somewhere).
func Command(bin, id string) ([]string, error) {
	if !binRe.MatchString(bin) || filepath.Clean(bin) != bin || !ValidID(id) {
		return nil, ErrUnsafe
	}
	return []string{bin, Subcommand, id}, nil
}
