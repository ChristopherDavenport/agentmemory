package main

import (
	"encoding/json"
	"testing"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agentmemory/filestore"
	"github.com/ChristopherDavenport/agenttool"
	"github.com/ChristopherDavenport/agenttool/mcpclient"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The command serves the directory's store: what a call saves is the file
// another program reads.
func TestTheCommandServesTheDirectory(t *testing.T) {
	dir := t.TempDir()
	st, ct := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- run(t.Context(), []string{"-dir", dir, "-scope", "user"}, st) }()
	remote, err := mcpclient.Connect(t.Context(), ct)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range remote.Tools() {
		if tool.Name() == agentmemory.SaveTool {
			if _, err := tool.Execute(t.Context(), agenttool.Call{Args: json.RawMessage(`{"name":"tea","content":"likes tea"}`)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := remote.Close(); err != nil {
		t.Fatal(err)
	}
	<-done // nil, or the in-memory pipe's own word for its close
	store, err := filestore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if e, err := store.Get(t.Context(), "user", "tea"); err != nil || e.Content != "likes tea" {
		t.Fatalf("the store holds %+v, %v", e, err)
	}
}

func TestTheCommandRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"-dir", t.TempDir()}, {"-dir", t.TempDir(), "-scope", "user=x"}, {"-scope", "user"}} {
		st, _ := sdk.NewInMemoryTransports()
		if err := run(t.Context(), args, st); err == nil {
			t.Errorf("run(%q) = nil, want an error", args)
		}
	}
}
