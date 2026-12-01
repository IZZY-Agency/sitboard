// Command sitboard starts a local board of the AI coding agents on this machine.
//
// It wires the adapters, the core and the server, listens on 127.0.0.1 only,
// prints the opening link (with the per-run token) once, and opens the browser
// unless --no-open is given.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IZZY-Agency/sitboard"
	"github.com/IZZY-Agency/sitboard/internal/adapters/agterm"
	"github.com/IZZY-Agency/sitboard/internal/adapters/claude"
	"github.com/IZZY-Agency/sitboard/internal/adapters/codex"
	"github.com/IZZY-Agency/sitboard/internal/adapters/github"
	"github.com/IZZY-Agency/sitboard/internal/adapters/gitlab"
	"github.com/IZZY-Agency/sitboard/internal/adapters/gitsrc"
	"github.com/IZZY-Agency/sitboard/internal/adapters/procs"
	"github.com/IZZY-Agency/sitboard/internal/adapters/tmux"
	"github.com/IZZY-Agency/sitboard/internal/buildinfo"
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/core"
	"github.com/IZZY-Agency/sitboard/internal/launch"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/server"
	"github.com/IZZY-Agency/sitboard/internal/source"
	"github.com/IZZY-Agency/sitboard/internal/state"
)

const defaultPort = 4317

// shutdownGrace bounds how long requests in flight may hold up exit. Event
// streams end at once (their context is cancelled first). After the grace the
// rest is closed: Shutdown alone waits up to 5 s for connections a browser
// opened ahead of time without sending a request.
const shutdownGrace = time.Second

// boardStopGrace bounds the wait for the board to stop (and save what
// catch-up learned since its last tick) before the state file closes. A
// stop takes milliseconds; a board stuck longer loses only that save.
const boardStopGrace = 2 * time.Second

func main() { os.Exit(mainCode()) }

// printLicenses writes sitboard's licence and the third-party notices.
func printLicenses(w io.Writer) {
	_, _ = io.WriteString(w, sitboard.Text())
}

func mainCode() int {
	if isLeftovers(os.Args[1:]) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return leftoversCode(ctx, os.Args[2:], os.Stdout, os.Stderr, leftoversMachine())
	}
	if id, ok := launcherArgs(os.Args[1:]); ok {
		return launcherCode(id, accountHome(), runtime.GOOS, launch.Env{
			Out:      os.Stdout,
			Getenv:   os.Getenv,
			Terminal: isTerminal(os.Stdin),
			Ask:      launch.AskTerminal(os.Stdin, os.Stdout),
			Flush:    launch.FlushTerminal(os.Stdin),
			Chdir:    os.Chdir,
			Run:      launch.ShellRunner(os.Stdin, os.Stdout, os.Stderr),
			Exec:     launch.ExecShell,
			Hold:     launch.HoldTerminal(os.Stdin),
		})
	}
	cfg, err := parseArgs(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if cfg.version {
		fmt.Printf("sitboard %s (%s)\n", buildinfo.Version, buildinfo.Commit)
		return 0
	}
	if cfg.licenses {
		printLicenses(os.Stdout)
		return 0
	}
	home, err := os.UserHomeDir()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "sitboard: no home folder:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exe, _ := os.Executable() // none: starts answer the command to copy
	env := runEnv{
		home:     home,
		account:  accountHome(),
		exe:      exe,
		out:      os.Stdout,
		sources:  realSources,
		open:     openBrowser,
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		lockWait: state.LockWait,
		colour:   colourFor(isTerminal(os.Stdout), os.Getenv),
		light:    lightTerminal(os.Getenv),
	}
	if err := run(ctx, cfg, env); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "sitboard:", err)
		return 1
	}
	return 0
}

// launcherArgs says whether args are `start <ticket>`, the launcher a
// start's new terminal session runs (internal/launch), and gives the ticket
// ("" when not exactly one is given: the launcher then refuses).
func launcherArgs(args []string) (string, bool) {
	if len(args) == 0 || args[0] != launch.Subcommand {
		return "", false
	}
	if len(args) != 2 {
		return "", true
	}
	return args[1], true
}

// launcherCode runs the launcher on the ticket id, found in the tickets
// folder under the account's home folder.
func launcherCode(id, home, goos string, env launch.Env) int {
	s := launch.Store{Dir: launch.Dir(home, goos), Home: home, Now: time.Now}
	return launch.Main(s, id, env)
}

// launcherFor is what a start's new session runs: this binary, with its
// tickets under the account's home folder. Without one it says why, in
// words the page shows as they are. Under --no-state (noState) there is
// none: that run writes nothing, a start ticket included.
func launcherFor(env runEnv, noState bool) (*server.Launcher, string) {
	switch {
	case noState:
		return nil, "sitboard runs with --no-state: it writes no start ticket"
	case env.exe == "":
		return nil, "sitboard cannot find its own path"
	case env.account == "":
		return nil, "sitboard cannot find this account's home folder"
	}
	// Each start checks the command again; a path no start can carry
	// offers no terminal at all.
	if _, err := launch.Command(env.exe, strings.Repeat("0", 32)); err != nil {
		return nil, "sitboard's own path cannot go on a new session's command line"
	}
	return &server.Launcher{Bin: env.exe, Tickets: launch.Store{Dir: launch.Dir(env.account, env.goos), Home: env.account, Now: time.Now}}, ""
}

// accountHome is this account's home folder as the user database gives it,
// absolute and clean; "" when it cannot be found. HOME is not used: the
// server and the launcher a terminal runs (with that terminal's HOME) must
// find the same tickets. (user.Current would fall back to HOME.)
func accountHome() string {
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil || !filepath.IsAbs(u.HomeDir) || filepath.Clean(u.HomeDir) != u.HomeDir {
		return ""
	}
	return u.HomeDir
}

type config struct {
	port       int
	portSet    bool // --port was given: never fall back to another port
	noOpen     bool
	noGitHub   bool
	noGitLab   bool
	roots      []string
	staleAfter time.Duration
	statePath  string // --state; "" is the platform's default file
	noState    bool   // --no-state: nothing is read from or written to disk
	version    bool
	licenses   bool
}

func parseArgs(args []string, stderr io.Writer) (config, error) {
	var cfg config
	var roots string
	fs := flag.NewFlagSet("sitboard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.IntVar(&cfg.port, "port", defaultPort, "port on 127.0.0.1; 0 picks a free one")
	fs.BoolVar(&cfg.noOpen, "no-open", false, "do not open the browser")
	fs.BoolVar(&cfg.noGitHub, "no-github", false, "never call gh: no pull request lookups on GitHub")
	fs.BoolVar(&cfg.noGitLab, "no-gitlab", false, "never call glab: no merge request or issue lookups on GitLab (with --no-github: nothing goes to GitHub or GitLab)")
	fs.StringVar(&roots, "roots", "", "comma-separated folders; only agents working under them are shown")
	fs.DurationVar(&cfg.staleAfter, "stale-after", 20*time.Minute, "a busy agent with no activity for this long is flagged stale")
	fs.StringVar(&cfg.statePath, "state", "", "`file` for seen marks, what Catch-up marked read, pinned issues and project groupings (default: ~/Library/Application Support/sitboard/state.json on macOS; elsewhere sitboard/state.json under $XDG_STATE_HOME, or ~/.local/state)")
	fs.BoolVar(&cfg.noState, "no-state", false, "keep seen marks, what Catch-up marked read, pinned issues and project groupings in memory only: no state file is read or written, and no start ticket is written")
	fs.BoolVar(&cfg.version, "version", false, "print the version and exit")
	fs.BoolVar(&cfg.licenses, "licenses", false, "print sitboard's licence and the third-party notices and exit")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "sitboard: unexpected argument %q\n", fs.Arg(0))
		return cfg, errors.New("unexpected argument")
	}
	stateSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "port":
			cfg.portSet = true
		case "state":
			stateSet = true
		}
	})
	if stateSet && strings.TrimSpace(cfg.statePath) == "" {
		_, _ = fmt.Fprintln(stderr, "sitboard: --state needs a file path")
		return cfg, errors.New("empty state")
	}
	if stateSet && cfg.noState {
		_, _ = fmt.Fprintln(stderr, "sitboard: use either --state or --no-state, not both")
		return cfg, errors.New("state and no-state")
	}
	if cfg.port < 0 || cfg.port > 65535 {
		_, _ = fmt.Fprintln(stderr, "sitboard: --port must be between 0 and 65535")
		return cfg, errors.New("bad port")
	}
	if cfg.staleAfter <= 0 {
		_, _ = fmt.Fprintln(stderr, "sitboard: --stale-after must be positive")
		return cfg, errors.New("bad stale-after")
	}
	cfg.roots = splitRoots(roots)
	return cfg, nil
}

// sources are the adapters, built per run.
type sources struct {
	watchers []source.Watcher
	repos    source.RepoResolver
	inv      source.RepoInventory // nil: Leftovers off
	folders  source.FolderUse
	prs      source.PRProvider // GitHub
	gitlab   core.GitLab       // nil: no GitLab source at all
	issues   map[model.Forge]source.IssueLister
	jumper   source.Jumper
	openers  map[contract.StartTerminal]source.Opener // a start's new session, by terminal
	toolDirs map[contract.StartTool]string            // the start tools' data folders, as their watchers have them
}

func realSources(cfg config, home string) sources {
	term := agterm.New(agterm.Options{})
	gh := github.New(github.Options{Off: cfg.noGitHub})
	issues := map[model.Forge]source.IssueLister{}
	if l, ok := gh.(source.IssueLister); ok {
		issues[model.ForgeGitHub] = l
	}
	gl := gitlab.NewSource(gitlab.Options{Off: cfg.noGitLab})
	if !cfg.noGitLab {
		issues[model.ForgeGitLab] = gl
	}
	tm := tmux.New(tmux.Options{AgtermOf: claude.AgtermIDOf, Raise: term, Alive: claude.ProcessAlive})
	codexHome := os.Getenv("CODEX_HOME")
	return sources{
		toolDirs: map[contract.StartTool]string{
			contract.StartClaude: claude.DataDir(home),
			contract.StartCodex:  codex.DataDir(home, codexHome),
		},
		watchers: []source.Watcher{
			claude.New(claude.Options{Home: home, TmuxOwns: tm.Owns}),
			codex.New(codex.Options{Home: home, CodexHome: codexHome}),
			term,
		},
		repos:   gitsrc.New(gitsrc.Options{}),
		inv:     gitsrc.NewInventory(gitsrc.Options{}),
		folders: procs.New(),
		prs:     gh,
		issues:  issues,
		gitlab:  gl,
		jumper: source.Jumpers{
			model.FocusAgterm: term,
			model.FocusTmux:   tm,
		},
		openers: map[contract.StartTerminal]source.Opener{
			contract.StartAgterm: term,
			contract.StartTmux:   tm,
		},
	}
}

// runEnv is what run takes from the outside world, so tests can replace it.
type runEnv struct {
	home    string
	exe     string // sitboard's own binary, which a start's new session runs; "": starts answer copy
	account string // this account's home folder, from the user database; the start tickets are under it; "": starts answer copy
	out     io.Writer
	sources func(config, string) sources
	open    func(link string) error
	goos    string
	getenv  func(string) string
	// lock takes the state file's lock; nil is state.Lock. lockWait is how
	// long it waits for another holder (state.LockWait outside tests).
	// openStore reads the state file; nil is state.Open.
	lock      func(ctx context.Context, file string, wait time.Duration) (*state.FileLock, error)
	lockWait  time.Duration
	openStore func(file string) (state.Store, error)
	// colour is how the start lines are written (colourNone: plain); light
	// takes the block's darker shades for a light terminal.
	colour colour
	light  bool
}

// selfPath is this binary's path, which the remove command Leftovers offers
// names; "" when it cannot be told, and then none is offered.
func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	return p
}

// run serves the board until ctx ends.
func run(ctx context.Context, cfg config, env runEnv) error {
	st, stateNotes, unlock, err := openState(ctx, cfg, env)
	if err != nil {
		if ctx.Err() != nil {
			return nil // stopped while waiting for the lock: nothing was started
		}
		return err
	}
	defer unlock()
	src := env.sources(cfg, env.home)

	board := core.New(core.Options{
		Repos:      src.repos,
		Inventory:  src.inv,
		Folders:    src.folders,
		PRs:        src.prs,
		GitLab:     src.gitlab,
		Issues:     src.issues,
		State:      st,
		StaleAfter: cfg.staleAfter,
		Roots:      cfg.roots,
		Self:       selfPath(),
	})
	statuses := make([]source.Status, 0, len(src.watchers)+3)
	for _, w := range src.watchers {
		statuses = append(statuses, w.Probe(ctx))
	}
	statuses = append(statuses, src.repos.Probe(ctx), src.prs.Probe(ctx))
	if src.gitlab != nil && cfg.noGitLab {
		// Switched off: the line says so at once and glab never runs.
		statuses = append(statuses, src.gitlab.Probe(ctx))
	}
	board.SetSources(statuses)

	// A stop asked for during the start (the lock wait can take seconds)
	// ends it before anything listens, prints a link or opens a browser.
	if ctx.Err() != nil {
		return nil
	}
	ln, note, err := listen(cfg.port, cfg.portSet)
	if err != nil {
		return err
	}
	addr := ln.Addr().String()
	token := newToken()

	// The board saves what catch-up learned since its last tick when it
	// stops; the store closes (deferred unlock) only after that, or after
	// boardStopGrace, so a stuck board cannot hang the exit.
	boardDone := make(chan struct{})
	defer func() {
		select {
		case <-boardDone:
		case <-time.After(boardStopGrace):
			log.Printf("core: did not stop within %s; what catch-up learned since its last tick may not be saved", boardStopGrace)
		}
	}()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A watcher that stops with an error takes its facts with it and shows
	// as failing. Sources are probed once: one missing at startup is not
	// picked up until sitboard restarts (accepted for the proof of concept).
	for _, w := range src.watchers {
		go func() {
			if err := w.Run(runCtx, board.Apply); err != nil && runCtx.Err() == nil {
				log.Printf("%s: %v", w.Kind(), err)
				board.DropSource(w.Kind(), "stopped with an error; restart sitboard")
			}
		}()
	}
	go func() {
		defer close(boardDone)
		if err := board.Run(runCtx); err != nil {
			log.Printf("core: %v", err)
		}
	}()
	if src.gitlab != nil && !cfg.noGitLab {
		// glab is probed once sitboard listens, in the background: a slow or
		// stuck glab delays nothing. Logins are per host and show on its line
		// once a session's merge requests need one.
		board.StartGitLabProbe(runCtx)
	}

	launcher, launcherOff := launcherFor(env, cfg.noState)
	if launcher != nil {
		// Tickets left by an earlier run go now, or when they expire.
		launcher.Tickets.Sweep()
	}
	srv := newHTTPServer(runCtx, server.New(server.Options{
		Board:       board,
		Jumper:      src.jumper,
		Openers:     src.openers,
		ToolDirs:    src.toolDirs,
		Launcher:    launcher,
		LauncherOff: launcherOff,
		Token:       token,
		Addr:        addr,
		Assets:      server.Dist(),
		Licenses:    sitboard.Text(),
	}))

	// The token is per run and dies with the process; this is the only place it is printed.
	link := "http://" + addr + "/?" + server.TokenParam + "=" + token
	notes := stateNotes
	if note != "" {
		notes = append(notes, note)
	}
	printStart(env.out, env.colour, env.light, startInfo{
		version:     buildinfo.Version,
		commit:      buildinfo.Commit,
		link:        link,
		notes:       notes,
		statuses:    statuses,
		gitlabLater: src.gitlab != nil && !cfg.noGitLab,
	})
	if !cfg.noOpen && env.open != nil {
		if err := env.open(link); err != nil {
			_, _ = fmt.Fprintln(env.out, "sitboard: could not open the browser; open the link above")
		}
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	cancel() // ends event streams, watchers and the clock
	shutdown, done := context.WithTimeout(context.Background(), shutdownGrace)
	defer done()
	if err := srv.Shutdown(shutdown); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		_ = srv.Close()
	}
	return nil
}

// newHTTPServer sets the timeouts. There is no ReadTimeout or WriteTimeout:
// the event stream stays open; the POST handlers bound their own body reads.
func newHTTPServer(ctx context.Context, h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
}

// listen binds 127.0.0.1 only. When the default port is taken (most often by
// another sitboard) it falls back to a free port and says so; a port given
// with --port is never replaced.
func listen(port int, explicit bool) (net.Listener, string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err == nil {
		return ln, "", nil
	}
	if explicit {
		return nil, "", fmt.Errorf("cannot listen on 127.0.0.1:%d (is another sitboard running? try --port 0): %w", port, err)
	}
	ln, err2 := net.Listen("tcp", "127.0.0.1:0")
	if err2 != nil {
		return nil, "", fmt.Errorf("cannot listen on 127.0.0.1: %w", err2)
	}
	_, got, _ := net.SplitHostPort(ln.Addr().String())
	return ln, fmt.Sprintf("port %d is taken (another sitboard?), using %s", port, got), nil
}

// openState opens the state store the flags ask for. Its order is the start
// order: the path is resolved and probed, then locked, then read; the port is
// taken only after (in run). It refuses a state file it could not write, so a
// board never runs while silently saving nothing, and one that another
// sitboard holds, so two boards never overwrite each other's marks. The notes,
// for the start lines, say which file is used when --state or --no-state was
// given (the default file is not named), and warn when the file could not be
// locked. unlock stops the store's writes and lets go of the lock; it is safe
// to call when there is none.
func openState(ctx context.Context, cfg config, env runEnv) (st state.Store, notes []string, unlock func(), err error) {
	unlock = func() {}
	if cfg.noState {
		return state.Memory(), []string{"no state file (--no-state): seen marks, what Catch-up marked read, pinned issues and groupings last until sitboard stops"}, unlock, nil
	}
	file := stateFile(env.home, env.goos, env.getenv)
	if cfg.statePath != "" {
		if file, err = statePath(cfg.statePath, env.home); err != nil {
			return nil, nil, unlock, err
		}
	}
	if file, err = state.Resolve(file); err != nil {
		return nil, nil, unlock, err
	}
	if cfg.statePath != "" {
		notes = append(notes, "state file "+file) // after links are followed: the file really used
	}
	open := env.openStore
	if open == nil {
		open = state.Open
	}
	if err := state.CheckWritable(file); err != nil {
		// A file of sitboard 0.4.0 or earlier in a folder it cannot write is
		// still served, in memory only (state.Open drops its old catch-up
		// marker and cannot save that). Such a run writes nothing, so it takes
		// no lock. Any other file there is refused, as before.
		if fi, serr := os.Stat(file); serr == nil && fi.Mode().IsRegular() {
			if st, oerr := open(file); oerr == nil && st.InMemory() {
				return st, append(notes, memoryNote), unlock, nil
			}
		}
		return nil, nil, unlock, err
	}
	lock := env.lock
	if lock == nil {
		lock = state.Lock
	}
	held, err := lock(ctx, file, env.lockWait)
	var busy *state.LockedError
	switch {
	case errors.As(err, &busy):
		return nil, nil, unlock, fmt.Errorf("%w; stop it, or give this one its own file with --state <path>, or run it with --no-state", err)
	case errors.Is(err, state.ErrLockUnsupported):
		notes = append(notes, "warning: could not lock the state file (its folder does not support locks); another sitboard on the same file would overwrite it")
	case err != nil:
		return nil, nil, unlock, err
	}
	release := func() { _ = held.Release() } // a nil lock releases nothing
	st, err = open(file)
	if err != nil {
		release()
		return nil, nil, unlock, err
	}
	if st.InMemory() {
		notes = append(notes, memoryNote)
	}
	// The store stops writing before the lock goes, so a write that comes
	// late (a watcher still stopping) never lands once another may hold it.
	return st, notes, func() { st.Close(); release() }, nil
}

// memoryNote is the start line for a state file this run cannot write.
const memoryNote = "warning: could not write the state file; seen marks, what Catch-up marks read, pinned issues and groupings last until sitboard stops"

// statePath makes a --state value absolute and clean; a leading "~/" is the
// home folder, as in --roots, so "--state=~/x" works without the shell. The
// value is taken as given, spaces included. "~user/x" is refused rather than
// read as a folder named "~user". A value spelt as a folder (ending in "/",
// or in a "." or ".." part) is refused rather than read as the file named like
// that folder: cleaning would turn "/a/new/." into the file "/a/new".
func statePath(p, home string) (string, error) {
	if strings.HasSuffix(p, "/") {
		return "", fmt.Errorf("--state %s ends in /: give a file path, not a folder", p)
	}
	if last := p[strings.LastIndex(p, "/")+1:]; last == "." || last == ".." {
		return "", fmt.Errorf("--state %s ends in %s: give a file path, not a folder", p, last)
	}
	if strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
		return "", fmt.Errorf("--state %s: only ~ and ~/ are understood; give the full path", p)
	}
	if p == "~" {
		p = home
	} else if rest, ok := strings.CutPrefix(p, "~/"); ok {
		p = filepath.Join(home, rest)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("--state %s: %w", p, err)
	}
	return abs, nil
}

// stateFile follows each platform's convention: macOS Application Support,
// elsewhere $XDG_STATE_HOME (default ~/.local/state).
func stateFile(home, goos string, getenv func(string) string) string {
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "sitboard", "state.json")
	}
	base := getenv("XDG_STATE_HOME")
	if base == "" || !filepath.IsAbs(base) {
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "sitboard", "state.json")
}

func splitRoots(s string) []string {
	var out []string
	for r := range strings.SplitSeq(s, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never fails on supported platforms
	return hex.EncodeToString(b)
}

// openBrowser hands the link to the platform's opener. It never prints anything.
func openBrowser(link string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	cmd := exec.Command(name, link)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
