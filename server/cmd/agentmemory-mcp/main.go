// Command agentmemory-mcp serves a filestore's memory over MCP on stdio.
//
//	agentmemory-mcp -dir ~/.memory -scope user -scope user-archive,archive -project .
//
// Each -scope is a scope the tools reach and what they may do in it: "rw",
// the default, "ro" or "append", with ",archive" for one whose entries are
// searched and not shown. -project adds the scope of a directory's project
// and its archive, which are the same for every program that names them by
// agentmemory's ProjectScope and ArchiveScope. They are fixed for the life of
// the process.
//
// What a person changed in the directory by hand is journaled when the
// command starts. The store is made private, and one that other users of the
// machine can read is refused without -shared.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agentmemory/filestore"
	"github.com/ChristopherDavenport/agentmemory/server"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], &sdk.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "agentmemory-mcp:", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, t sdk.Transport) error {
	var scopes []server.Scope
	flags := flag.NewFlagSet("agentmemory-mcp", flag.ContinueOnError)
	dir := flags.String("dir", "", "the store's directory")
	shared := flags.Bool("shared", false, "serve a store other users of this machine can read, as one kept in a repository")
	flags.Func("scope", "a scope to serve, name[=rw|ro|append][,archive]; may be repeated", func(v string) error {
		s, err := server.ParseScope(v)
		scopes = append(scopes, s)
		return err
	})
	flags.Func("project", "a directory whose project's scope to serve, and its archive", func(v string) error {
		abs, err := filepath.Abs(v)
		if err != nil {
			return err
		}
		project := agentmemory.ProjectScope(filepath.Base(abs), abs)
		scopes = append(scopes,
			server.Scope{Name: project, Access: agentmemory.ReadWrite},
			server.Scope{Name: agentmemory.ArchiveScope(project), Access: agentmemory.ReadWrite, Archive: true})
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dir == "" || flags.NArg() > 0 {
		return errors.New("agentmemory-mcp takes -dir <directory> and one or more of -scope <name> and -project <directory>, and no other argument")
	}
	if err := private(*dir, *shared); err != nil {
		return err
	}
	store, err := filestore.Open(*dir)
	if err != nil {
		return err
	}
	if _, err := store.Reconcile(ctx); err != nil {
		return err
	}
	s, err := server.New("agentmemory", version(), store, scopes...)
	if err != nil {
		return err
	}
	return s.Run(ctx, t)
}

// version is the module version the command was built at, "(devel)" for a build
// from a working tree.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// private makes the store's directory for its owner alone when there is
// none, and refuses one that others can enter unless shared.
func private(dir string, shared bool) error {
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	// Windows reports no such permissions.
	if mode := info.Mode().Perm(); mode&0o077 != 0 && !shared && runtime.GOOS != "windows" {
		return fmt.Errorf("%s can be read by other users of this machine (mode %04o): make it private with chmod 700, or give -shared", dir, mode)
	}
	return nil
}
