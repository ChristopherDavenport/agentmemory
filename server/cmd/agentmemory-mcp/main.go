// Command agentmemory-mcp serves a filestore's memory tools over MCP on
// stdio.
//
//	agentmemory-mcp -dir ~/.memory -scope user -scope rules=ro -scope user-archive=append,archive
//
// Each -scope is a scope the tools reach and what they may do in it: "rw",
// the default, "ro" or "append", with ",archive" for one whose entries are
// searched and not shown. They are fixed for the life of the process.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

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
	flags.Func("scope", "a scope to serve, name[=rw|ro|append][,archive]; may be repeated", func(v string) error {
		s, err := server.ParseScope(v)
		scopes = append(scopes, s)
		return err
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *dir == "" || flags.NArg() > 0 {
		return errors.New("agentmemory-mcp takes -dir <directory> and one or more -scope <name>, and no other argument")
	}
	store, err := filestore.Open(*dir)
	if err != nil {
		return err
	}
	s, err := server.New("agentmemory", "", store, scopes...)
	if err != nil {
		return err
	}
	return s.Run(ctx, t)
}
