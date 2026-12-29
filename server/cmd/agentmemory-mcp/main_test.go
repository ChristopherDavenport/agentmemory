package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agentmemory/filestore"
	"github.com/ChristopherDavenport/agenttool"
	"github.com/ChristopherDavenport/agenttool/mcpclient"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// serve runs the command with args, and gives what a client of it has.
func serve(t *testing.T, use func(*mcpclient.Remote), args ...string) {
	t.Helper()
	st, ct := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- run(t.Context(), args, st) }()
	remote, err := mcpclient.Connect(t.Context(), ct)
	if err != nil {
		t.Fatal(err)
	}
	use(remote)
	if err := remote.Close(); err != nil {
		t.Fatal(err)
	}
	<-done // nil, or the in-memory pipe's own word for its close
}

func execute(t *testing.T, remote *mcpclient.Remote, name, args string) {
	t.Helper()
	for _, tool := range remote.Tools() {
		if tool.Name() == name {
			if _, err := tool.Execute(t.Context(), agenttool.Call{Args: json.RawMessage(args)}); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("the command serves no %s", name)
}

// The command serves the directory's store: what a call saves is the file
// another program reads, in the scope that program gives the project.
func TestTheCommandServesTheDirectory(t *testing.T) {
	dir, work := filepath.Join(t.TempDir(), "memory"), t.TempDir()
	project := agentmemory.ProjectScope(filepath.Base(work), work)
	serve(t, func(remote *mcpclient.Remote) {
		execute(t, remote, agentmemory.SaveTool, `{"scope":"user","name":"tea","content":"likes tea"}`)
		execute(t, remote, agentmemory.SaveTool, `{"scope":"`+string(project)+`","name":"build","content":"make check"}`)
		execute(t, remote, agentmemory.InsertTool, `{"content":"a passage"}`)
	}, "-dir", dir, "-scope", "user", "-project", work)
	if info, err := os.Stat(dir); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("the store's directory is %v, %v, want it private", info, err)
	}
	store, err := filestore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if e, err := store.Get(t.Context(), "user", "tea"); err != nil || e.Content != "likes tea" {
		t.Errorf("the store holds %+v, %v", e, err)
	}
	if e, err := store.Get(t.Context(), project, "build"); err != nil || e.Content != "make check" {
		t.Errorf("the project's scope holds %+v, %v", e, err)
	}
	if es, err := store.List(t.Context(), agentmemory.ArchiveScope(project)); err != nil || len(es) != 1 {
		t.Errorf("the project's archive holds %+v, %v", es, err)
	}

	// What a person changes by hand is journaled at the next start.
	file := filepath.Join(dir, "user", "tea.md")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(data), "likes tea", "likes coffee", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	serve(t, func(*mcpclient.Remote) {}, "-dir", dir, "-scope", "user")
	var last agentmemory.Change
	for c, err := range store.Journal(t.Context(), 0) {
		if err != nil {
			t.Fatal(err)
		}
		last = c
	}
	if last.Source != agentmemory.SourceReconciled || last.Entry.Content != "likes coffee" {
		t.Errorf("the journal ends with %+v, want the person's edit", last)
	}
}

func TestTheCommandRefusesBadArguments(t *testing.T) {
	private := func() string { return filepath.Join(t.TempDir(), "memory") }
	open := private()
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	refused := [][]string{nil, {"-dir", private()}, {"-dir", private(), "-scope", "user=x"}, {"-scope", "user"}}
	if runtime.GOOS != "windows" {
		refused = append(refused, []string{"-dir", open, "-scope", "user"})
	}
	for _, args := range refused {
		st, _ := sdk.NewInMemoryTransports()
		if err := run(t.Context(), args, st); err == nil {
			t.Errorf("run(%q) = nil, want an error", args)
		}
	}
	serve(t, func(*mcpclient.Remote) {}, "-dir", open, "-shared", "-scope", "user")
}

// A client sees which version of the command serves it.
func TestTheCommandNamesItsVersion(t *testing.T) {
	st, ct := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- run(t.Context(), []string{"-dir", filepath.Join(t.TempDir(), "memory"), "-scope", "user"}, st)
	}()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info := client.InitializeResult().ServerInfo; info.Name != "agentmemory" || info.Version == "" {
		t.Errorf("serverInfo = %+v, want a version", info)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
}
