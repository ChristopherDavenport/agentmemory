package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agentmemory/server"
	"github.com/ChristopherDavenport/agenttool"
	"github.com/ChristopherDavenport/agenttool/mcpclient"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func connect(t *testing.T, store agentmemory.Store, scopes ...server.Scope) *mcpclient.Remote {
	t.Helper()
	s, err := server.New("memory", "1", store, scopes...)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := sdk.NewInMemoryTransports()
	ss, err := s.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := mcpclient.Connect(t.Context(), ct, mcpclient.WithClaims(), mcpclient.WithRecords(agentmemory.WriteNS))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = remote.Close()
		_ = ss.Wait()
	})
	return remote
}

func names(tools []agenttool.Tool) []string {
	var out []string
	for _, t := range tools {
		out = append(out, t.Name())
	}
	slices.Sort(out)
	return out
}

func find(t *testing.T, tools []agenttool.Tool, name string) agenttool.Tool {
	t.Helper()
	i := slices.IndexFunc(tools, func(t agenttool.Tool) bool { return t.Name() == name })
	if i < 0 {
		t.Fatalf("no tool %s in %v", name, names(tools))
	}
	return tools[i]
}

func call(t *testing.T, tools []agenttool.Tool, name, args string) (agenttool.Result, error) {
	t.Helper()
	return find(t, tools, name).Execute(t.Context(), agenttool.Call{ID: "c", Args: json.RawMessage(args)})
}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// A served tool is the in-process one to a harness: its description, its
// schema, its annotations, its flow, its claims, its answers and its
// records.
func TestServedToolsAreTheStoresTools(t *testing.T) {
	entry := agentmemory.Entry{Scope: "user", Name: "tea", Content: "likes tea", Meta: map[string]string{"description": "a drink"}}
	here, there := agentmemory.NewMemStore(), agentmemory.NewMemStore()
	for _, s := range []agentmemory.Store{here, there} {
		if _, err := s.Put(t.Context(), entry); err != nil {
			t.Fatal(err)
		}
	}
	direct := agentmemory.Tools(here, []agentmemory.Scope{"user", "user-archive"}, agentmemory.WithReadScopes("rules"), agentmemory.WithRead(), agentmemory.WithArchive("user-archive"), agentmemory.WithInsert("user-archive"))
	served := connect(t, there, server.Scope{Name: "user", Access: agentmemory.ReadWrite}, server.Scope{Name: "user-archive", Access: agentmemory.ReadWrite, Archive: true}, server.Scope{Name: "rules", Access: agentmemory.ReadOnly}).Tools()
	if a, b := names(direct), names(served); !slices.Equal(a, b) {
		t.Fatalf("served %v, want %v", b, a)
	}
	for _, d := range direct {
		s := find(t, served, d.Name())
		if s.Description() != d.Description() {
			t.Errorf("%s: description %q, want %q", d.Name(), s.Description(), d.Description())
		}
		if !sameJSON(t, s.Parameters(), d.Parameters()) {
			t.Errorf("%s: schema %s, want %s", d.Name(), s.Parameters(), d.Parameters())
		}
		if a, b := agenttool.AnnotationsOf(d), agenttool.AnnotationsOf(s); a.ReadOnly != b.ReadOnly || a.Destructive != b.Destructive || a.Title != b.Title {
			t.Errorf("%s: annotations %+v, want %+v", d.Name(), b, a)
		}
		if a, ok := agenttool.FlowOf(d); ok {
			if b, _ := agenttool.FlowOf(s); !reflect.DeepEqual(a.Reads, b.Reads) || a.Sends != b.Sends {
				t.Errorf("%s: flow %+v, want %+v", d.Name(), b, a)
			}
		}
		if a, b := agenttool.IsFactual(d), agenttool.IsFactual(s); a != b {
			t.Errorf("%s: claims facts %v, want %v", d.Name(), b, a)
		}
		args := json.RawMessage(`{"scope":"user","name":"tea","query":"tea"}`)
		if a, b := agenttool.ReplayOf(t.Context(), d, args), agenttool.ReplayOf(t.Context(), s, args); a != b {
			t.Errorf("%s: replay %v, want %v", d.Name(), b, a)
		}
	}
	for _, c := range []struct{ tool, args string }{
		{agentmemory.SaveTool, `{"scope":"user","name":"train","content":"likes trains","meta":{"description":"travel"}}`},
		{agentmemory.PatchTool, `{"scope":"user","name":"tea","old_text":"tea","new_text":"green tea"}`},
		{agentmemory.ReadTool, `{"scope":"user","name":"tea"}`},
		{agentmemory.ForgetTool, `{"scope":"user","name":"tea"}`},
		{agentmemory.PatchTool, `{"scope":"user","name":"tea","old_text":"tea","new_text":"x"}`},
		{agentmemory.SaveTool, `{"scope":"rules","name":"x","content":"y"}`},
		{agentmemory.SaveTool, `{"scope":"user-archive","name":"x","content":"y"}`},
	} {
		a, aerr := call(t, direct, c.tool, c.args)
		b, berr := call(t, served, c.tool, c.args)
		// A call the schema refuses is refused in the server's words, since
		// it checks the arguments before the tool does.
		if (aerr == nil) != (berr == nil) || aerr != nil && !strings.Contains(berr.Error(), aerr.Error()) && !strings.Contains(berr.Error(), "invalid arguments") {
			t.Errorf("%s %s: error %v, want %v", c.tool, c.args, berr, aerr)
		}
		if text := b.Output.String(); aerr == nil && text != a.Output.String() {
			t.Errorf("%s %s: %q, want %q", c.tool, c.args, text, a.Output.String())
		}
		ra, _ := agenttool.RecordOf(a.Details)
		if ra == nil {
			continue
		}
		rb, _ := agenttool.RecordOf(b.Details)
		var wa, wb agentmemory.WriteRecord
		if rb == nil || rb.NS != agentmemory.WriteNS || json.Unmarshal(ra.Data, &wa) != nil || json.Unmarshal(rb.Data, &wb) != nil {
			t.Fatalf("%s: record %+v, want %+v", c.tool, rb, ra)
		}
		if wa.Tool != wb.Tool || wa.Change.Seq != wb.Change.Seq || wa.Change.Entry.Hash != wb.Change.Entry.Hash || wa.Change.Prev != wb.Change.Prev || wa.Change.Entry.Deleted != wb.Change.Entry.Deleted {
			t.Errorf("%s: record %+v, want %+v", c.tool, wb, wa)
		}
	}
}

// Access is fixed by the scopes: the tools served, the scopes each takes,
// and what a call naming another gets.
func TestAccess(t *testing.T) {
	store := agentmemory.NewMemStore()
	for _, s := range []agentmemory.Scope{"notes", "log", "rules"} {
		if _, err := store.Put(t.Context(), agentmemory.Entry{Scope: s, Name: "one", Content: "first"}); err != nil {
			t.Fatal(err)
		}
	}
	readers := []string{agentmemory.ReadTool, agentmemory.SearchTool}
	for _, tc := range []struct {
		name   string
		scopes []server.Scope
		want   []string
	}{
		{"read only", []server.Scope{{Name: "rules", Access: agentmemory.ReadOnly}}, readers},
		{"append only", []server.Scope{{Name: "log", Access: agentmemory.AppendOnly}}, append([]string{agentmemory.InsertTool}, readers...)},
		{"read and write", []server.Scope{{Name: "notes", Access: agentmemory.ReadWrite}}, append([]string{agentmemory.ForgetTool, agentmemory.PatchTool, agentmemory.SaveTool}, readers...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slices.Sort(tc.want)
			if got := names(connect(t, store, tc.scopes...).Tools()); !slices.Equal(got, tc.want) {
				t.Fatalf("tools = %v, want %v", got, tc.want)
			}
		})
	}
	all := connect(t, store, server.Scope{Name: "notes", Access: agentmemory.ReadWrite}, server.Scope{Name: "log", Access: agentmemory.AppendOnly}, server.Scope{Name: "rules", Access: agentmemory.ReadOnly}).Tools()
	for _, c := range []struct {
		tool, args string
		ok         bool
	}{
		{agentmemory.InsertTool, `{"scope":"log","content":"second"}`, true},
		{agentmemory.InsertTool, `{"scope":"notes","content":"second"}`, false},
		{agentmemory.InsertTool, `{"scope":"rules","content":"second"}`, false},
		{agentmemory.SaveTool, `{"scope":"log","name":"one","content":"changed"}`, false},
		{agentmemory.PatchTool, `{"scope":"log","name":"one","old_text":"first","new_text":"changed"}`, false},
		{agentmemory.ForgetTool, `{"scope":"log","name":"one"}`, false},
		{agentmemory.ForgetTool, `{"scope":"rules","name":"one"}`, false},
		{agentmemory.ReadTool, `{"scope":"log","name":"one"}`, true},
		{agentmemory.SaveTool, `{"scope":"other","name":"one","content":"x"}`, false},
	} {
		if _, err := call(t, all, c.tool, c.args); (err == nil) != c.ok {
			t.Errorf("%s %s: err = %v, want ok %v", c.tool, c.args, err, c.ok)
		}
	}
}

func TestParseScope(t *testing.T) {
	for in, want := range map[string]server.Scope{
		"user":                        {Name: "user", Access: agentmemory.ReadWrite},
		"rules=ro":                    {Name: "rules", Access: agentmemory.ReadOnly},
		"user-archive=append,archive": {Name: "user-archive", Access: agentmemory.AppendOnly, Archive: true},
		"user-archive,archive":        {Name: "user-archive", Access: agentmemory.ReadWrite, Archive: true},
	} {
		if got, err := server.ParseScope(in); err != nil || got != want {
			t.Errorf("ParseScope(%q) = %+v, %v, want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "User", "user=", "user=rwx", "user=ro,hidden"} {
		if got, err := server.ParseScope(in); err == nil {
			t.Errorf("ParseScope(%q) = %+v, want an error", in, got)
		}
	}
	if _, err := server.New("m", "", agentmemory.NewMemStore()); err == nil {
		t.Error("New took no scopes")
	}
	s := server.Scope{Name: "user", Access: agentmemory.ReadWrite}
	if _, err := server.New("m", "", agentmemory.NewMemStore(), s, s); err == nil {
		t.Error("New took a scope twice")
	}
}

// The snapshot is the store as a host renders it: the same block, byte for
// byte, under the host's own bound, and no word of an archive but its name.
func TestTheSnapshotRendersAsTheStore(t *testing.T) {
	store := agentmemory.NewMemStore()
	for _, e := range []agentmemory.Entry{
		{Scope: "user", Name: "tea", Content: "likes tea\n\n# and <tags> & \u2028", Meta: map[string]string{"description": "a drink"}},
		{Scope: "user", Name: "long", Content: strings.Repeat("x", 900)},
		{Scope: "rules", Name: "tabs", Content: "use tabs"},
		{Scope: "user-archive", Name: "old", Content: "kept"},
	} {
		if _, err := store.Put(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	remote := connect(t, store, server.Scope{Name: "user", Access: agentmemory.ReadWrite}, server.Scope{Name: "rules", Access: agentmemory.ReadOnly}, server.Scope{Name: "user-archive", Access: agentmemory.AppendOnly, Archive: true})
	res, err := remote.Session().ReadResource(t.Context(), &sdk.ReadResourceParams{URI: agentmemory.SnapshotURI})
	if err != nil {
		t.Fatal(err)
	}
	var snap agentmemory.Snapshot
	if err := json.Unmarshal([]byte(res.Contents[0].Text), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Scopes) != 3 || snap.Scopes[1].Access != agentmemory.ReadOnly || !snap.Scopes[2].Archive || snap.Scopes[2].Entries != nil {
		t.Fatalf("scopes = %+v", snap.Scopes)
	}
	for _, sc := range snap.Scopes[:2] {
		want, err := store.List(t.Context(), sc.Scope)
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range want {
			if a, b := agentmemory.EntryPart(e, store.MaxEntryBytes()), agentmemory.EntryPart(sc.Entries[i], snap.MaxEntryBytes); a.Text != b.Text || e.Hash != sc.Entries[i].Hash {
				t.Errorf("%s/%s renders %q, want %q", sc.Scope, e.Name, b.Text, a.Text)
			}
		}
	}
}

// A client that renders nothing has the server's instructions: how to use the
// tools, and an index of the entries.
func TestAPlainClientIsToldWhatIsRemembered(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := agentmemory.NewMemStore(agentmemory.WithClock(func() time.Time { at = at.Add(time.Hour); return at }))
	put := func(scope agentmemory.Scope, name, description string) {
		t.Helper()
		if _, err := store.Put(t.Context(), agentmemory.Entry{Scope: scope, Name: name, Content: "the content of " + name, Meta: map[string]string{"description": description}}); err != nil {
			t.Fatal(err)
		}
	}
	scopes := []server.Scope{{Name: "user", Access: agentmemory.ReadWrite}, {Name: "project", Access: agentmemory.ReadWrite}, {Name: "user-archive", Access: agentmemory.ReadWrite, Archive: true}}
	told := func(scopes ...server.Scope) string {
		t.Helper()
		return connect(t, store, scopes...).Session().InitializeResult().Instructions
	}
	if got := told(scopes...); !strings.Contains(got, "Nothing is remembered yet.") {
		t.Errorf("an empty store's instructions = %q", got)
	}
	put("user", "style", "How to answer")
	put("project", "build", "")
	put("user-archive", "old", "kept away")
	got := told(scopes...)
	for _, want := range []string{agentmemory.SaveTool, agentmemory.InsertTool, "\n- user/style: How to answer\n- project/build"} {
		if !strings.Contains(got, want) {
			t.Errorf("the instructions do not hold %q: %s", want, got)
		}
	}
	if strings.Contains(got, "kept away") || strings.Contains(got, "the content of") {
		t.Errorf("the instructions show an archive's entry or content: %s", got)
	}
	// A reader is not told of tools there are not.
	if got := told(server.Scope{Name: "user", Access: agentmemory.ReadOnly}); strings.Contains(got, agentmemory.SaveTool) || strings.Contains(got, agentmemory.InsertTool) {
		t.Errorf("read-only instructions name a writer: %s", got)
	}

	// Past the bound the list is cut, and says so.
	for i := range 80 {
		put("user", fmt.Sprintf("u-%02d", i), strings.Repeat("ü", 100))
	}
	for i := range 5 {
		put("project", fmt.Sprintf("p-%d", i), "short")
	}
	got = told(scopes...)
	if len(got) > 4<<10 || !utf8.ValidString(got) {
		t.Errorf("the instructions are %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	shown := strings.Count(got, "\n- ")
	if want := fmt.Sprintf("\n(the list is cut here: %d more, which memory_search finds)", 87-shown); !strings.HasSuffix(got, want) {
		t.Errorf("the instructions end %q, want %q", got[len(got)-60:], want)
	}
	for name, in := range map[string]bool{"user/u-79": true, "user/style": false, "project/p-4": false} {
		if strings.Contains(got, "- "+name) != in {
			t.Errorf("%s in the index = %v, want %v", name, !in, in)
		}
	}
}

// A write lands only on what the host says the model was shown, and is
// journaled under the session it names.
func TestAWriteIsHeldToItsBase(t *testing.T) {
	store := agentmemory.NewMemStore()
	put := func(content string) string {
		c, err := store.Put(t.Context(), agentmemory.Entry{Scope: "user", Name: "tea", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		return c.Entry.Hash
	}
	remote := connect(t, store, server.Scope{Name: "user", Access: agentmemory.ReadWrite})
	send := func(tool, args string, meta any) *sdk.CallToolResult {
		res, err := remote.Session().CallTool(t.Context(), &sdk.CallToolParams{Meta: sdk.Meta{agentmemory.CallMetaKey: meta}, Name: tool, Arguments: json.RawMessage(args)})
		if err != nil {
			return &sdk.CallToolResult{IsError: true}
		}
		return res
	}
	shown := put("likes tea")
	now := put("likes coffee")
	save, forget := `{"name":"tea","content":"likes water"}`, `{"name":"tea"}`
	for _, c := range []struct{ tool, args string }{{agentmemory.SaveTool, save}, {agentmemory.ForgetTool, forget}} {
		res := send(c.tool, c.args, agentmemory.CallMeta{Base: shown})
		if text := res.Content[0].(*sdk.TextContent).Text; !res.IsError || !strings.Contains(text, "not what you were shown") {
			t.Errorf("%s over a change = %q, want a refusal", c.tool, text)
		}
	}
	if !send(agentmemory.SaveTool, save, "not an object").IsError {
		t.Error("a write with a base that cannot be read went through")
	}
	if e, err := store.Get(t.Context(), "user", "tea"); err != nil || e.Hash != now {
		t.Fatalf("the entry is %+v, %v, want it as it was", e, err)
	}
	if res := send(agentmemory.SaveTool, save, agentmemory.CallMeta{Base: now, Session: "s-1"}); res.IsError {
		t.Fatalf("a save of what was shown = %+v", res.Content[0])
	}
	var last agentmemory.Change
	for c, err := range store.Journal(t.Context(), 0) {
		if err != nil {
			t.Fatal(err)
		}
		last = c
	}
	if last.Session != "s-1" || last.Prev != now {
		t.Fatalf("the journal's last record is %+v", last)
	}
	if res := send(agentmemory.ForgetTool, forget, agentmemory.CallMeta{}); res.IsError {
		t.Fatalf("a forget with no base = %+v", res.Content[0])
	}
}
