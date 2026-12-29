// Package server serves an agentmemory store over MCP: the tools
// [agentmemory.Tools] builds, over scopes and access fixed when the server
// is made, through agenttool's mcpserver. A harness that speaks MCP then
// has the store's tools with their schemas, annotations, flow and replay
// claims, and each write's journal record, as it would in process.
//
// Beside the tools it gives [agentmemory.Snapshot], the scopes' entries as
// data, as the resource [agentmemory.SnapshotURI], for a host that shows
// its model a memory block, and it holds a write to what the host says the
// model was shown, [agentmemory.CallMeta]. A client that is no such host has
// the server's instructions to show.
//
// The server holds the store and nothing else. Which of its text a model
// is shown, whether that text is trusted, and whether a call may run are
// the host's to decide.
//
// The command agentmemory-mcp serves a filestore over stdio.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agenttool"
	"github.com/ChristopherDavenport/agenttool/mcpserver"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Scope is one scope a server serves.
type Scope struct {
	Name   agentmemory.Scope
	Access agentmemory.Access
	// Archive says the scope is searched and not shown: a host leaves its
	// entries out of the block it renders. An archive that may be written
	// takes memory_insert.
	Archive bool
}

// ParseScope reads a scope as the command's flag spells it: the name, then
// "=" and the access, "rw" without it, then ",archive" for an archive:
// "user", "rules=ro", "user-archive=append,archive".
func ParseScope(s string) (Scope, error) {
	rest, archive := strings.CutSuffix(s, ",archive")
	name, access, ok := strings.Cut(rest, "=")
	if !ok {
		access = string(agentmemory.ReadWrite)
	}
	sc := Scope{Name: agentmemory.Scope(name), Access: agentmemory.Access(access), Archive: archive}
	return sc, sc.check()
}

func (s Scope) check() error {
	if err := agentmemory.CheckScope(s.Name); err != nil {
		return err
	}
	if !slices.Contains([]agentmemory.Access{agentmemory.ReadWrite, agentmemory.ReadOnly, agentmemory.AppendOnly}, s.Access) {
		return fmt.Errorf("scope %s: access %q is not one of rw, ro and append", s.Name, s.Access)
	}
	return nil
}

// inserts says that memory_insert adds to the scope.
func (s Scope) inserts() bool {
	return s.Access == agentmemory.AppendOnly || s.Access == agentmemory.ReadWrite && s.Archive
}

// New returns an MCP server of store's tools over scopes: the tools
// [agentmemory.Tools] builds, memory_read always among them, since a
// server cannot tell whether its host shows an entry's content. A tool no
// scope's access allows is not served, and one that a scope's does not
// allow refuses the scope, by its schema and in its description. The
// refusal is the schema check's, which names the scopes there are: an MCP
// server checks a call's arguments before the tool sees them.
//
// For a client that shows its model a server's instructions, they say how
// to use the tools and list the entries there are now, names and
// descriptions in at most 4 KiB. New reads the store for them, so a host
// that serves many sessions for a long time makes a server for each.
func New(name, version string, store agentmemory.Store, scopes ...Scope) (*sdk.Server, error) {
	tools, err := tools(store, scopes)
	if err != nil {
		return nil, fmt.Errorf("agentmemory server: %w", err)
	}
	words, err := instructions(context.Background(), store, scopes)
	if err != nil {
		return nil, fmt.Errorf("agentmemory server: %w", err)
	}
	s, err := mcpserver.Options{Instructions: words}.NewServer(name, version, tools...)
	if err != nil {
		return nil, err
	}
	s.AddReceivingMiddleware(takeCallMeta)
	s.AddResource(&sdk.Resource{
		URI:         agentmemory.SnapshotURI,
		Name:        "memory",
		Description: "The scopes this server serves and their entries as JSON, for a host that renders them for its model.",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		data, err := snapshot(ctx, store, scopes)
		if err != nil {
			return nil, err
		}
		return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(data)}}}, nil
	})
	return s, nil
}

// snapshot is the scopes as they stand, as JSON.
func snapshot(ctx context.Context, store agentmemory.Store, scopes []Scope) ([]byte, error) {
	out := agentmemory.Snapshot{MaxEntryBytes: store.MaxEntryBytes()}
	for _, s := range scopes {
		sc := agentmemory.SnapshotScope{Scope: s.Name, Access: s.Access, Archive: s.Archive}
		if !s.Archive {
			var err error
			if sc.Entries, err = store.List(ctx, s.Name); err != nil {
				return nil, err
			}
		}
		out.Scopes = append(out.Scopes, sc)
	}
	return json.Marshal(out)
}

// tools builds the tools from agentmemory's sets. An append-only scope is
// a read scope to the set that saves, patches and forgets, and
// memory_insert is taken from a set over the scopes that take it.
func tools(store agentmemory.Store, scopes []Scope) ([]agenttool.Tool, error) {
	if len(scopes) == 0 {
		return nil, errors.New("no scopes")
	}
	var write, read, insert, archive []agentmemory.Scope
	seen := map[agentmemory.Scope]bool{}
	for _, s := range scopes {
		if err := s.check(); err != nil {
			return nil, err
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("scope %s is given twice", s.Name)
		}
		seen[s.Name] = true
		if s.Access == agentmemory.ReadWrite {
			write = append(write, s.Name)
			if s.Archive {
				archive = append(archive, s.Name)
			}
		} else {
			read = append(read, s.Name)
		}
		if s.inserts() {
			insert = append(insert, s.Name)
		}
	}
	var out []agenttool.Tool
	main, opts := write, []agentmemory.ToolOption{agentmemory.WithArchive(archive...), agentmemory.WithReadScopes(read...), agentmemory.WithRead()}
	if len(write) == 0 {
		main, opts = read, []agentmemory.ToolOption{agentmemory.WithRead()}
	} else {
		out = named(agentmemory.Tools(based{store}, main, opts...), agentmemory.SaveTool, agentmemory.PatchTool, agentmemory.ForgetTool)
	}
	out = append(out, named(agentmemory.Tools(store, main, opts...), agentmemory.SearchTool, agentmemory.ReadTool)...)
	if len(insert) > 0 {
		out = append(out, named(agentmemory.Tools(store, insert, agentmemory.WithInsert(insert...)), agentmemory.InsertTool)...)
	}
	return out, nil
}

func named(tools []agenttool.Tool, names ...string) []agenttool.Tool {
	return slices.DeleteFunc(tools, func(t agenttool.Tool) bool { return !slices.Contains(names, t.Name()) })
}

// takeCallMeta puts what the host's [agentmemory.CallMeta] says on the
// call's context.
func takeCallMeta(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		if call, ok := req.(*sdk.CallToolRequest); ok {
			if raw, ok := call.Params.Meta[agentmemory.CallMetaKey]; ok {
				var m agentmemory.CallMeta
				data, err := json.Marshal(raw)
				if err == nil {
					err = json.Unmarshal(data, &m)
				}
				if err != nil {
					// Not a write without its condition.
					return nil, fmt.Errorf("_meta %s: %w", agentmemory.CallMetaKey, err)
				}
				ctx = agentmemory.WithCallMeta(agentmemory.WithSession(ctx, m.Session), m)
			}
		}
		return next(ctx, method, req)
	}
}

// based is the store as the tools that change an entry write it: only over
// the content the host says the model was shown.
type based struct{ agentmemory.Store }

func (b based) Put(ctx context.Context, e agentmemory.Entry, opts ...agentmemory.PutOption) (*agentmemory.Change, error) {
	c, err := b.Store.Put(ctx, e, onBase(ctx, opts)...)
	return c, changed(ctx, err)
}

func (b based) Forget(ctx context.Context, scope agentmemory.Scope, name string, opts ...agentmemory.PutOption) (*agentmemory.Change, error) {
	c, err := b.Store.Forget(ctx, scope, name, onBase(ctx, opts)...)
	return c, changed(ctx, err)
}

func onBase(ctx context.Context, opts []agentmemory.PutOption) []agentmemory.PutOption {
	if base := agentmemory.CallMetaFrom(ctx).Base; base != "" {
		return append(slices.Clone(opts), agentmemory.IfHash(base)) // the last of a kind wins
	}
	return opts
}

// changed tells a write refused for its base in terms of what the model
// was shown.
func changed(ctx context.Context, err error) error {
	var ce *agentmemory.ConflictError
	if agentmemory.CallMetaFrom(ctx).Base == "" || !errors.As(err, &ce) || ce.Meta {
		return err
	}
	return fmt.Errorf("%s/%s is not what you were shown: it changed since, or is gone, so nothing was written; read it with %s, and write again if it should still change", ce.Scope, ce.Name, agentmemory.ReadTool)
}
