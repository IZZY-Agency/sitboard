// Package server serves the API and the embedded page, behind the security
// layer: loopback Host only, same-origin requests only, and the per-run token.
//
// The page and every API route sit behind the same checks. Seven POST
// actions change something (jump, mark seen, mark catch-up read, forget a
// grouping, set a folder's grouping, pin or unpin an issue, start an agent on
// an issue); nothing else does. Only jump and start reach outside sitboard:
// jump focuses a terminal session, and start opens a new one that shows a
// command and runs it only on the owner's Enter there.
// Transcript text is never served: the board holds only derived fields.
package server

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/app"
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/launch"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// The web build (npm run build in web/) writes into dist/. Only dist/.keep is
// tracked, so a fresh checkout still compiles and serves the "not built" page.
//
//go:embed all:dist
var dist embed.FS

// Dist returns the embedded page files.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded at build time; it always exists
	}
	return sub
}

// Options configure the handler.
type Options struct {
	Board  app.Board
	Jumper source.Jumper
	Token  string // per-run token; every request must carry it (link once, then the cookie)
	Addr   string // the address the listener is bound to, "127.0.0.1:<port>"
	Assets fs.FS  // the page files, normally Dist()
	// Licenses is the licence text served at PathLicenses: sitboard's licence
	// and the third-party notices. Empty: that path is not found.
	Licenses string
	// Openers open a new session for a start of an agent on an issue, by
	// terminal (agterm, tmux). A terminal with none is never offered.
	Openers map[contract.StartTerminal]source.Opener
	// ToolOnPath says whether a start tool's executable is on the server's
	// PATH; nil looks it up with exec.LookPath. A tool is offered and started
	// when it is there or its data directory is.
	ToolOnPath func(contract.StartTool) bool
	// ToolDirs are the start tools' data directories, as their watchers are
	// configured; each is looked at when the options or a start are answered.
	ToolDirs map[contract.StartTool]string
	// Launcher is what a start's new session runs; nil: every start
	// answers the command to copy, and no terminal is offered.
	Launcher *Launcher
	// LauncherOff says why there is no Launcher, in words the page shows as
	// they are: the note of every start's answer.
	LauncherOff string
	// Now is the clock of the start hold; nil means time.Now.
	Now func() time.Time
}

// Launcher is sitboard's own binary, whose start subcommand a new session
// runs with a ticket that works once, and the tickets it reads.
type Launcher struct {
	Bin     string // the binary's absolute path
	Tickets launch.Store
}

// PathLicenses serves Options.Licenses as plain text, behind the same checks
// as every other path.
const PathLicenses = "/licenses.txt"

// New returns the HTTP handler.
func New(opts Options) http.Handler {
	apiH, pageH := api(opts), page(opts.Assets)
	route := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/"):
			apiH.ServeHTTP(w, r)
		case r.URL.Path == PathLicenses:
			licenses(opts.Licenses).ServeHTTP(w, r)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			pageH.ServeHTTP(w, r)
		default:
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	return secure(opts.Token, opts.Addr, route)
}
