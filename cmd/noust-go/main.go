// SPDX-License-Identifier: AGPL-3.0-or-later

// Command noust-go is the native, unprivileged side-by-side entry point.
// No command here shells out to Python or starts a system service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/salman0ansari/noust-go"
	"github.com/salman0ansari/noust-go/internal/backupgo"
	"github.com/salman0ansari/noust-go/internal/cli"
	"github.com/salman0ansari/noust-go/internal/deliveryworker"
	"github.com/salman0ansari/noust-go/internal/edit"
	"github.com/salman0ansari/noust-go/internal/gate"
	"github.com/salman0ansari/noust-go/internal/jobs"
	"github.com/salman0ansari/noust-go/internal/notifications"
	"github.com/salman0ansari/noust-go/internal/panel"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/releasesinfo"
	"github.com/salman0ansari/noust-go/internal/state"
)

const usage = `noust-go · unprivileged Noust 4.3 snapshot tools

` + cli.Usage + "\n" + recipeUsage + "\n" + workspaceUsage + "\n" + manifestUsage + "\n" + edit.Usage + "\n" + release.Usage + releaseServeUsage + releaseReloadUsage + releaseSupervisorUsage + deliveryworker.Usage + "\n" + backupgo.Usage + "\n" + siteUsage + "\n" + databaseUsage + "\n" + variablesUsage + `
  noust-go web token --new                      output a new, dedicated viewer token
  noust-go web start --token-file PATH          read-only console, 127.0.0.1:8080
                    [--host 127.0.0.1|::1] [--port PORT]
  noust-go --version                            show runtime versions

For inventory and the console, set NOUST_DATA_DIR to a private directory with a closed
state/noust.db copy. Never pass a running installation or its credentials.
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "help" || args[0] == "-h")) {
		fmt.Fprint(out, usage)
		return 0
	}
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Fprintf(out, "noust-go %s (%s %s/%s; SQLite %s; schema %d)\n", gate.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH, state.SQLiteVersion(), state.SchemaVersion)
		return 0
	}
	// Workspace impact reads descriptors only, never snapshot state.
	if args[0] == "workspace" {
		return runWorkspace(ctx, args[1:], out, stderr)
	}
	// The embedded catalogue is independent of the snapshot and the host.
	if args[0] == "recipe" {
		return runRecipe(ctx, args[1:], false, out, stderr)
	}
	if len(args) > 1 && args[0] == "--json" && args[1] == "recipe" {
		return runRecipe(ctx, args[2:], true, out, stderr)
	}
	if len(args) > 1 && args[0] == "--json" && args[1] == "manifest" {
		leaf := append([]string(nil), args[2:]...)
		return runManifest(ctx, append(leaf, "--json"), os.Stdin, out, stderr)
	}
	if args[0] == "manifest" {
		return runManifest(ctx, args[1:], os.Stdin, out, stderr)
	}
	if args[0] == "snapshot" {
		return edit.Run(ctx, args[1:], out, stderr)
	}
	if args[0] == "variables" {
		return runVariables(ctx, args[1:], os.Stdin, out, stderr)
	}
	if args[0] == "database" {
		return runDatabase(ctx, args[1:], os.Stdin, out, stderr)
	}
	if args[0] == "site" {
		if len(args) > 1 && (args[1] == "review-local" || args[1] == "verify-local" || args[1] == "backup-local") {
			return runSiteBinding(ctx, args[1:], os.Stdin, out, stderr)
		}
		return runSite(ctx, args[1:], out, stderr)
	}
	// "drills" reads SQLite like the other inventory commands. Keep the
	// archive parser and stdin out of that path, even on malformed queries.
	if args[0] == "backup" && !cli.Handles(args) {
		return backupgo.Run(ctx, args[1:], os.Stdin, out, stderr)
	}
	if args[0] == "delivery" {
		return deliveryworker.Run(ctx, args[1:], out, stderr)
	}
	if args[0] == "release" {
		if len(args) > 1 && args[1] == "supervise-local" {
			return runReleaseSupervise(ctx, args[2:], out, stderr)
		}
		if len(args) > 1 && args[1] == "serve-reload-local" {
			return runReleaseReload(ctx, args[2:], out, stderr)
		}
		if len(args) > 1 && args[1] == "serve-local" {
			return runReleaseServe(ctx, args[2:], out, stderr)
		}
		if len(args) > 1 && args[1] == "check-local" {
			return runReleaseCheck(ctx, args[2:], out, stderr)
		}
		return release.Run(ctx, args[1:], out, stderr)
	}
	if cli.Handles(args) {
		if !cli.NeedsSnapshot(args) {
			return cli.Run(ctx, nil, args, out, stderr)
		}
		open := snapshot
		if cli.RequiresOwnedSnapshot(args) {
			open = ownedSnapshot
		}
		db, err := open()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer db.Close()
		return cli.Run(ctx, db, args, out, stderr)
	}
	if args[0] == "web" {
		return web(ctx, args[1:], out, stderr)
	}
	fmt.Fprintln(stderr, "Unsupported command. See 'noust-go --help' for the available native subset.")
	return 2
}

func snapshot() (*state.Store, error) {
	dir := os.Getenv("NOUST_DATA_DIR")
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return nil, errors.New("set NOUST_DATA_DIR to an absolute, clean private snapshot directory")
	}
	return state.Open(filepath.Join(dir, "state", "noust.db"))
}

func web(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, usage)
		return 0
	}
	if len(args) == 2 && args[0] == "token" && args[1] == "--new" {
		token, err := gate.GenerateToken()
		if err != nil {
			fmt.Fprintln(stderr, "Could not generate a viewer token.")
			return 1
		}
		if _, err = fmt.Fprintln(out, token); err != nil {
			return 1
		}
		return 0
	}
	if args[0] != "start" && args[0] != "serve" {
		fmt.Fprintln(stderr, "Supported web commands: token --new, start.")
		return 2
	}
	f := flag.NewFlagSet("web start", flag.ContinueOnError)
	f.SetOutput(stderr)
	var host, tokenFile string
	var port int
	f.StringVar(&host, "host", "127.0.0.1", "loopback address only")
	f.StringVar(&host, "H", "127.0.0.1", "alias for --host")
	f.IntVar(&port, "port", 8080, "local TCP port")
	f.IntVar(&port, "p", 8080, "alias for --port")
	f.StringVar(&tokenFile, "token-file", "", "absolute private viewer credential path (required)")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if f.NArg() != 0 || tokenFile == "" || (host != "127.0.0.1" && host != "::1") || port < 1 || port > 65535 {
		fmt.Fprintln(stderr, "Use --token-file PATH, --host 127.0.0.1 or ::1, and --port 1 through 65535.")
		return 2
	}
	if os.Geteuid() == 0 {
		fmt.Fprintln(stderr, "Run the viewer as an ordinary user, never as root.")
		return 1
	}
	db, err := snapshot()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer db.Close()
	handler, err := viewer(db, tokenFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		fmt.Fprintln(stderr, "Cannot bind the loopback listener:", err)
		return 1
	}
	fmt.Fprintf(out, "Read-only snapshot: http://%s/login?with=token&next=/apps\n", listener.Addr())
	if err := serve(ctx, listener, handler); err != nil {
		fmt.Fprintln(stderr, "Console stopped:", err)
		return 1
	}
	return 0
}

func viewer(db *state.Store, tokenFile string) (http.Handler, error) {
	if db.StaticDemo() {
		return nil, errors.New("static demos are CLI-only; no site or console is served")
	}
	app := panel.New(db, noustgo.Assets())
	// All dispatch happens inside one existing local credential/origin gate.
	// The new projections add no live server or settings authority.
	app = jobs.Wrap(db, app)
	app = notifications.Wrap(db, app)
	app = releasesinfo.Wrap(app)
	return gate.New(tokenFile, app)
}

func serve(ctx context.Context, l net.Listener, h http.Handler) error {
	server := &http.Server{
		Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(drain); err != nil {
			_ = server.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
