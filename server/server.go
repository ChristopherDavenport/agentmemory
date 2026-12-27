// Package server serves an agentmemory store over MCP: the tools
// [agentmemory.Tools] builds, over scopes and access fixed when the server
// is made, through agenttool's mcpserver. A harness that speaks MCP then
// has the store's tools with their schemas, annotations, flow and replay
// claims, and each write's journal record, as it would in process.
//
// The server holds the store and nothing else. Which of its text a model
// is shown, whether that text is trusted, and whether a call may run are
// the host's to decide.
//
// The command agentmemory-mcp serves a filestore over stdio.
package server

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agenttool"
	"github.com/ChristopherDavenport/agenttool/mcpserver"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Access is what the tools may do in a scope.
type Access string

const (
	// ReadWrite is every tool but memory_insert, which an archive adds.
	ReadWrite Access = "rw"
	// ReadOnly is memory_search and memory_read.
	ReadOnly Access = "ro"
	// AppendOnly is memory_insert beside the two that read: an entry is
	// added under a name of its own and never changed or removed.
	AppendOnly Access = "append"
)

// Scope is one scope a server serves.
type Scope struct {
	Name   agentmemory.Scope
	Access Access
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
		access = string(ReadWrite)
	}
	sc := Scope{Name: agentmemory.Scope(name), Access: Access(access), Archive: archive}
	return sc, sc.check()
}

func (s Scope) check() error {
	if err := agentmemory.CheckScope(s.Name); err != nil {
		return err
	}
	if !slices.Contains([]Access{ReadWrite, ReadOnly, AppendOnly}, s.Access) {
		return fmt.Errorf("scope %s: access %q is not one of rw, ro and append", s.Name, s.Access)
	}
	return nil
}

// New returns an MCP server of store's tools over scopes: the tools
// [agentmemory.Tools] builds, memory_read always among them, since a
// server cannot tell whether its host shows an entry's content. A tool no
// scope's access allows is not served, and one that a scope's does not
// allow refuses the scope, by its schema and in its description. The
// refusal is the schema check's, which names the scopes there are: an MCP
// server checks a call's arguments before the tool sees them.
func New(name, version string, store agentmemory.Store, scopes ...Scope) (*sdk.Server, error) {
	tools, err := tools(store, scopes)
	if err != nil {
		return nil, fmt.Errorf("agentmemory server: %w", err)
	}
	return mcpserver.NewServer(name, version, tools...)
}

// tools builds the tools from agentmemory's sets. An append-only scope is
// a read scope to the set that saves, patches and forgets, and
// memory_insert is taken from a set over the scopes that take it.
func tools(store agentmemory.Store, scopes []Scope) ([]agenttool.Tool, error) {
	if len(scopes) == 0 {
		return nil, errors.New("no scopes")
	}
	var write, read, insert []agentmemory.Scope
	seen := map[agentmemory.Scope]bool{}
	for _, s := range scopes {
		if err := s.check(); err != nil {
			return nil, err
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("scope %s is given twice", s.Name)
		}
		seen[s.Name] = true
		if s.Access == ReadWrite {
			write = append(write, s.Name)
		} else {
			read = append(read, s.Name)
		}
		if s.Access == AppendOnly || s.Access == ReadWrite && s.Archive {
			insert = append(insert, s.Name)
		}
	}
	var out []agenttool.Tool
	if len(write) > 0 {
		out = agentmemory.Tools(store, write, agentmemory.WithReadScopes(read...), agentmemory.WithRead())
	} else {
		out = named(agentmemory.Tools(store, read, agentmemory.WithRead()), agentmemory.SearchTool, agentmemory.ReadTool)
	}
	if len(insert) > 0 {
		out = append(out, named(agentmemory.Tools(store, insert, agentmemory.WithInsert(insert...)), agentmemory.InsertTool)...)
	}
	return out, nil
}

func named(tools []agenttool.Tool, names ...string) []agenttool.Tool {
	return slices.DeleteFunc(tools, func(t agenttool.Tool) bool { return !slices.Contains(names, t.Name()) })
}
