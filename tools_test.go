package agentmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agenttool"
)

// call runs the named tool with raw JSON arguments and returns the text
// the model would see, or the error.
func call(t *testing.T, tools []agenttool.Tool, name, args string) (string, error) {
	t.Helper()
	return callIn(t, context.Background(), tools, name, args)
}

// callIn is call under ctx, which may carry a session.
func callIn(t *testing.T, ctx context.Context, tools []agenttool.Tool, name, args string) (string, error) {
	t.Helper()
	for _, tool := range tools {
		if tool.Name() != name {
			continue
		}
		res, err := tool.Execute(ctx, agenttool.Call{ID: "call_1", Args: json.RawMessage(args)})
		if err != nil {
			return "", err
		}
		return res.Output.String(), nil
	}
	t.Fatalf("no tool %q", name)
	return "", nil
}

func TestToolsShape(t *testing.T) {
	store := NewMemStore()
	tools := Tools(store, []Scope{"user", "project"})
	if err := agenttool.Set(tools).Validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{SaveTool, PatchTool, ForgetTool, SearchTool}
	if len(tools) != len(want) {
		t.Fatalf("Tools offers %d tools, want %d: memory_read only with an index scope or WithRead", len(tools), len(want))
	}
	for i, tool := range tools {
		if tool.Name() != want[i] {
			t.Errorf("tool %d = %s, want %s", i, tool.Name(), want[i])
		}
		scopes := "Scopes: user, project; name one on every call."
		if tool.Name() == SearchTool {
			scopes = "Scopes: user, project; all of them when scopes is left out."
		}
		if !strings.Contains(tool.Description(), scopes) {
			t.Errorf("%s description does not name the scopes: %s", tool.Name(), tool.Description())
		}
		if agenttool.IsStrict(tool) {
			t.Errorf("%s is strict; meta is a map", tool.Name())
		}
	}
	// The schema names the arguments the plan gives each tool, and the
	// scopes the product allows, so the model is steered by what it is
	// sent and not by prose alone.
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum  []string `json:"enum"`
			Items struct {
				Enum []string `json:"enum"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tools[0].Parameters(), &schema); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(schema.Required) != "[scope name content]" || len(schema.Properties) != 4 {
		t.Errorf("memory_save schema: required %v, %d properties", schema.Required, len(schema.Properties))
	}
	if fmt.Sprint(schema.Properties["scope"].Enum) != "[user project]" {
		t.Errorf("memory_save schema: scope enum %v", schema.Properties["scope"].Enum)
	}
	for _, tool := range tools {
		if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
			t.Fatal(err)
		}
		if tool.Name() == SearchTool {
			if fmt.Sprint(schema.Properties["scopes"].Items.Enum) != "[user project]" {
				t.Errorf("%s schema: scopes items enum %v", tool.Name(), schema.Properties["scopes"].Items.Enum)
			}
			continue
		}
		if fmt.Sprint(schema.Properties["scope"].Enum) != "[user project]" || schema.Required[0] != "scope" {
			t.Errorf("%s schema: scope enum %v, required %v", tool.Name(), schema.Properties["scope"].Enum, schema.Required)
		}
	}
	// With one scope there is nothing to choose, so the argument stays
	// optional and the enum still says what it may be.
	one := Tools(store, []Scope{"user"})
	if err := agenttool.Set(one).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(one[0].Parameters(), &schema); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(schema.Required) != "[name content]" || fmt.Sprint(schema.Properties["scope"].Enum) != "[user]" {
		t.Errorf("one-scope schema: required %v, scope enum %v", schema.Required, schema.Properties["scope"].Enum)
	}
	if !strings.Contains(one[0].Description(), "Scope: user, the only one; the argument may be left out.") {
		t.Errorf("one-scope description: %s", one[0].Description())
	}
	if !strings.Contains(tools[0].Description(), "at most 4096 bytes") {
		t.Errorf("memory_save description does not name the bound: %s", tools[0].Description())
	}
	if !strings.Contains(tools[3].Description(), "up to 5 entries") || !strings.Contains(tools[3].Description(), "16384 bytes") {
		t.Errorf("memory_search description does not name its defaults: %s", tools[3].Description())
	}
}

func TestToolsPanics(t *testing.T) {
	for name, scopes := range map[string][]Scope{"none": nil, "bad": {"User"}, "twice": {"user", "user"}} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Tools did not panic")
				}
			}()
			Tools(NewMemStore(), scopes)
		})
	}
}

func TestToolsFailures(t *testing.T) {
	store := NewMemStore(WithMaxEntryBytes(256))
	tools := Tools(store, []Scope{"user", "project"}, WithSearchLimit(2), WithSearchBytes(300))
	ctx := context.Background()
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "style", Content: "Short answers. Short code.", Meta: map[string]string{"description": "How to answer"}}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		tool string
		args string
		want string // a substring of the error the model sees
	}{
		// The scopes are in the schema, so a scope outside them and a
		// call that omits one come back as schema errors the model can
		// read and retry on.
		{"save: other scope", SaveTool, `{"scope":"secret","name":"a","content":"x"}`, `invalid arguments: scope: expected one of ["user", "project"], got "secret"`},
		{"save: no scope", SaveTool, `{"name":"a","content":"x"}`, `invalid arguments: missing required property "scope"`},
		{"save: bad name", SaveTool, `{"scope":"user","name":"Not Kebab","content":"x"}`, `name "Not Kebab" is not kebab-case`},
		{"save: empty content", SaveTool, `{"scope":"user","name":"a","content":""}`, `has no content`},
		{"save: over the bound, new", SaveTool, `{"scope":"user","name":"big","content":"` + strings.Repeat("x", 257) + `"}`, `entry user/big is 257 bytes, over the 256 byte limit; split it or trim it`},
		{"save: over the bound, existing", SaveTool, `{"scope":"user","name":"style","content":"` + strings.Repeat("x", 300) + `"}`, `entry user/style is 300 bytes, over the 256 byte limit; it holds 26 bytes now`},
		{"save: bad meta", SaveTool, `{"scope":"user","name":"a","content":"x","meta":{"Type":"y"}}`, `meta key "Type" is not kebab-case`},

		{"patch: missing entry", PatchTool, `{"scope":"user","name":"nope","old_text":"a","new_text":"b"}`, `no such entry: user/nope; memory_save creates an entry`},
		{"patch: absent text", PatchTool, `{"scope":"user","name":"style","old_text":"Long","new_text":"b"}`, `old_text does not appear in user/style`},
		{"patch: repeated text", PatchTool, `{"scope":"user","name":"style","old_text":"Short","new_text":"Long"}`, `old_text appears 2 times in user/style; include more of the surrounding text`},
		{"patch: empty old", PatchTool, `{"scope":"user","name":"style","old_text":"","new_text":"b"}`, `old_text is empty`},
		{"patch: to empty", PatchTool, `{"scope":"user","name":"style","old_text":"Short answers. Short code.","new_text":""}`, `has no content; use forget`},
		{"patch: other scope", PatchTool, `{"scope":"secret","name":"style","old_text":"a","new_text":"b"}`, `invalid arguments: scope: expected one of ["user", "project"], got "secret"`},
		{"patch: no scope", PatchTool, `{"name":"style","old_text":"a","new_text":"b"}`, `invalid arguments: missing required property "scope"`},
		// An omitted new_text would decode to the empty string and
		// delete old_text, so the schema has to be the one that answers.
		{"patch: no new_text", PatchTool, `{"scope":"user","name":"style","old_text":"Short"}`, `invalid arguments: missing required property "new_text"`},
		{"patch: no old_text", PatchTool, `{"scope":"user","name":"style","new_text":"Long"}`, `invalid arguments: missing required property "old_text"`},
		{"save: no content", SaveTool, `{"scope":"user","name":"style"}`, `invalid arguments: missing required property "content"`},
		{"search: no query", SearchTool, `{"scopes":["user"]}`, `invalid arguments: missing required property "query"`},
		{"search: scope outside the enum", SearchTool, `{"query":"x","scopes":["user","secret"]}`, `invalid arguments: scopes[1]: expected one of ["user", "project"], got "secret"`},
		{"save: wrong type", SaveTool, `{"scope":"user","name":"style","content":5}`, `invalid arguments: content: expected string, got 5`},
		{"forget: missing", ForgetTool, `{"scope":"user","name":"nope"}`, `no such entry: user/nope`},
		{"forget: other scope", ForgetTool, `{"scope":"secret","name":"style"}`, `invalid arguments: scope: expected one of ["user", "project"], got "secret"`},
		{"forget: no scope", ForgetTool, `{"name":"style"}`, `invalid arguments: missing required property "scope"`},
		{"search: empty query", SearchTool, `{"query":"  "}`, `query is empty`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := call(t, tools, tt.tool, tt.args)
			if err == nil {
				t.Fatalf("succeeded with %q, want an error containing %q", out, tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
	// Nothing above changed the store.
	if es, _ := store.List(ctx, "user"); len(es) != 1 || es[0].Content != "Short answers. Short code." {
		t.Errorf("store after failures = %+v", es)
	}
	if n := journalLen(store); n != 1 {
		t.Errorf("journal has %d records after failures, want 1", n)
	}
}

func TestToolsHappyPath(t *testing.T) {
	store := NewMemStore()
	tools := Tools(store, []Scope{"user", "project"}, WithSearchLimit(2), WithSearchBytes(64))
	ctx := WithSession(context.Background(), "sess-1")
	_ = ctx

	out, err := call(t, tools, SaveTool, `{"scope":"user","name":"style","content":"Short answers.\n","meta":{"description":"How to answer","type":"feedback"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Saved user/style (15 of 4096 bytes) " + Hash("Short answers.\n") + " — created; meta set (description, type)"; out != want {
		t.Errorf("save = %q, want %q", out, want)
	}
	if _, err := call(t, tools, SaveTool, `{"scope":"project","name":"build","content":"Run make check.\n"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, SaveTool, `{"scope":"user","name":"long","content":"`+strings.Repeat("Prefers Go. ", 8)+`"}`); err != nil {
		t.Fatal(err)
	}

	out, err = call(t, tools, PatchTool, `{"scope":"user","name":"style","old_text":"Short","new_text":"Long"}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Patched user/style (14 of 4096 bytes) " + Hash("Long answers.\n"); out != want {
		t.Errorf("patch = %q, want %q", out, want)
	}
	got, _ := store.Get(context.Background(), "user", "style")
	if got.Content != "Long answers.\n" || got.Meta["type"] != "feedback" {
		t.Errorf("entry after patch = %+v; meta must survive a patch", got)
	}
	// A patch that removes text.
	if _, err := call(t, tools, PatchTool, `{"scope":"project","name":"build","old_text":" check","new_text":""}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(context.Background(), "project", "build"); got.Content != "Run make.\n" {
		t.Errorf("entry after removing patch = %q", got.Content)
	}

	out, err = call(t, tools, SearchTool, `{"query":"answers"}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := "1 match in user, project for \"answers\".\n\nuser/style (14 bytes): How to answer\nLong answers.\n"; out != want {
		t.Errorf("search = %q, want %q", out, want)
	}
	// The limit caps the count and the byte bound caps the content.
	if _, err := call(t, tools, SaveTool, `{"scope":"user","name":"another","content":"Go go go."}`); err != nil {
		t.Fatal(err)
	}
	out, err = call(t, tools, SearchTool, `{"query":"GO","scopes":["user"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "2 matches in user for \"GO\".\n") || !strings.Contains(out, "\nuser/another (9 bytes)\nGo go go.\n") ||
		!strings.Contains(out, "Not shown, over the 64 byte result limit; search for them by name: user/long (96 bytes)") {
		t.Errorf("search with caps = %q", out)
	}
	out, err = call(t, tools, SearchTool, `{"query":"go","limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "1 match in user, project for \"go\".\n") {
		t.Errorf("search with limit = %q", out)
	}
	out, err = call(t, tools, SearchTool, `{"query":"rust"}`)
	if err != nil || out != "No entries in user, project match \"rust\"." {
		t.Errorf("search with no match = %q, %v", out, err)
	}

	out, err = call(t, tools, ForgetTool, `{"scope":"project","name":"build"}`)
	if err != nil || out != "Forgot project/build" {
		t.Errorf("forget = %q, %v", out, err)
	}
	if _, err := store.Get(context.Background(), "project", "build"); !errors.Is(err, ErrNotFound) {
		t.Errorf("entry after forget: %v", err)
	}
}

// TestSaveMeta covers what a save does to an entry's metadata: a call
// that leaves meta out keeps what is there, because the model that
// rewrites the content is not saying to drop the description; an
// explicit empty object is how it clears it; and the result says which
// happened.
func TestSaveMeta(t *testing.T) {
	store := NewMemStore()
	tools := Tools(store, []Scope{"user"})
	ctx := context.Background()
	steps := []struct {
		name string
		args string
		out  string
		meta map[string]string
	}{
		{"create with meta", `{"name":"style","content":"a","meta":{"description":"How the user likes answers"}}`,
			"created; meta set (description)", map[string]string{"description": "How the user likes answers"}},
		{"replace without meta keeps it", `{"name":"style","content":"bb"}`,
			"replaced 1 bytes; meta kept (description)", map[string]string{"description": "How the user likes answers"}},
		{"replace with meta replaces it", `{"name":"style","content":"ccc","meta":{"type":"feedback"}}`,
			"replaced 2 bytes; meta replaced (type)", map[string]string{"type": "feedback"}},
		{"an empty object clears it", `{"name":"style","content":"dddd","meta":{}}`,
			"replaced 3 bytes; meta cleared", nil},
		{"and then there is none to keep", `{"name":"style","content":"eeeee"}`,
			"replaced 4 bytes; no meta", nil},
		{"create without meta", `{"name":"bare","content":"x"}`, "created; no meta", nil},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			out, err := call(t, tools, SaveTool, step.args)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(out, " — "+step.out) {
				t.Errorf("save = %q, want it to end with %q", out, step.out)
			}
			name := "style"
			if strings.Contains(step.args, `"bare"`) {
				name = "bare"
			}
			got, err := store.Get(ctx, "user", name)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Meta) != len(step.meta) {
				t.Fatalf("meta = %v, want %v", got.Meta, step.meta)
			}
			for k, v := range step.meta {
				if got.Meta[k] != v {
					t.Errorf("meta[%s] = %q, want %q", k, got.Meta[k], v)
				}
			}
		})
	}
	// A save is anchored in what it read, so the journal shows a write
	// that landed on something else.
	if lost, err := LostUpdates(ctx, store, 0); err != nil || len(lost) != 0 {
		t.Errorf("LostUpdates over saves that were not overtaken = %+v, %v", lost, err)
	}
}

// interposing runs a function between a tool's read and its write,
// which is where another channel's write lands in the race that used
// to leave no trace.
type interposing struct {
	*MemStore
	before func()
}

func (i *interposing) Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error) {
	if i.before != nil {
		f := i.before
		i.before = nil
		f()
	}
	return i.MemStore.Put(ctx, e, opts...)
}

// TestSaveShowsALostUpdate is the round 2 probe's scenario through the
// tools: two channels save one entry from one state, the later write
// wins whole, and the journal now says which fact went.
func TestSaveShowsALostUpdate(t *testing.T) {
	mem := NewMemStore()
	store := &interposing{MemStore: mem}
	tools := Tools(store, []Scope{"user"})
	ctx := context.Background()
	if _, err := call(t, tools, SaveTool, `{"name":"profile","content":"Chris. Timezone Europe/London."}`); err != nil {
		t.Fatal(err)
	}
	base, err := mem.Get(ctx, "user", "profile")
	if err != nil {
		t.Fatal(err)
	}
	// Telegram writes while Slack's save is between its read and its
	// write.
	store.before = func() {
		if _, err := mem.Put(WithSession(ctx, "telegram"),
			Entry{Scope: "user", Name: "profile", Content: "Chris. Timezone Europe/London. Prefers Go."},
			BasedOn(base.Hash)); err != nil {
			t.Error(err)
		}
	}
	if _, err := call(t, tools, SaveTool, `{"name":"profile","content":"Chris. Timezone Europe/London. Lives in Bristol."}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get(ctx, "user", "profile"); strings.Contains(got.Content, "Prefers Go") {
		t.Fatal("the fixture did not overwrite the other channel's write")
	}
	lost, err := LostUpdates(ctx, mem, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(lost) != 1 {
		t.Fatalf("LostUpdates = %+v, want the save that landed on Telegram's write", lost)
	}
	if lost[0].Change.Seq != 3 || lost[0].Change.Prev != base.Hash ||
		lost[0].Over != Hash("Chris. Timezone Europe/London. Prefers Go.") ||
		lost[0].Change.Replaced != lost[0].Over {
		t.Errorf("LostUpdates[0] = %+v", lost[0])
	}
}

// TestPatchRace runs two patches on one entry at once. Each is anchored
// in old_text and written with IfHash, so both land: the second to
// write re-reads and re-applies rather than clobbering the first.
func TestPatchRace(t *testing.T) {
	store := NewMemStore()
	tools := Tools(store, []Scope{"user"})
	ctx := context.Background()
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "profile", Content: "Chris. Timezone Europe/London. Editor: unknown. Language: unknown."}); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 20; round++ {
		if _, err := store.Put(ctx, Entry{Scope: "user", Name: "profile", Content: "Chris. Timezone Europe/London. Editor: unknown. Language: unknown."}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, args := range []string{
			`{"name":"profile","old_text":"Editor: unknown","new_text":"Editor: Neovim"}`,
			`{"name":"profile","old_text":"Language: unknown","new_text":"Language: Go"}`,
		} {
			wg.Add(1)
			go func(args string) {
				defer wg.Done()
				if _, err := call(t, tools, PatchTool, args); err != nil {
					errs <- err
				}
			}(args)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("round %d: %v", round, err)
		}
		got, _ := store.Get(ctx, "user", "profile")
		if got.Content != "Chris. Timezone Europe/London. Editor: Neovim. Language: Go." {
			t.Fatalf("round %d: %q", round, got.Content)
		}
	}
	// An edit whose anchor another writer removed fails out loud.
	if _, err := call(t, tools, PatchTool, `{"name":"profile","old_text":"Editor: unknown","new_text":"Editor: Emacs"}`); err == nil || !strings.Contains(err.Error(), "old_text does not appear") {
		t.Errorf("patch with a removed anchor = %v", err)
	}
}

// conflicting is a store whose Put fails with ErrConflict a set number
// of times, to exercise the patch tool's retry bound.
type conflicting struct {
	*MemStore
	fails int
}

func (c *conflicting) Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error) {
	if c.fails > 0 {
		c.fails--
		return nil, &ConflictError{Scope: e.Scope, Name: e.Name, Want: "sha256:want", Have: "sha256:have"}
	}
	return c.MemStore.Put(ctx, e, opts...)
}

func TestPatchGivesUp(t *testing.T) {
	store := &conflicting{MemStore: NewMemStore(), fails: patchAttempts}
	if _, err := store.MemStore.Put(context.Background(), Entry{Scope: "user", Name: "a", Content: "x y"}); err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"})
	_, err := call(t, tools, PatchTool, `{"name":"a","old_text":"x","new_text":"z"}`)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "after 4 attempts; another session keeps changing it") {
		t.Errorf("patch under constant conflict = %v", err)
	}
	store.fails = patchAttempts - 1
	if out, err := call(t, tools, PatchTool, `{"name":"a","old_text":"x","new_text":"z"}`); err != nil || !strings.HasPrefix(out, "Patched user/a") {
		t.Errorf("patch under a passing conflict = %q, %v", out, err)
	}
}

// TestWriteRecordDetails checks the seam a recorder reads: every write
// carries the journal record it produced as Recordable details, under
// one namespace, and a search carries none because it writes nothing.
func TestWriteRecordDetails(t *testing.T) {
	store := NewMemStore()
	tools := Tools(store, []Scope{"user"})
	ctx := WithSession(context.Background(), "sess-w")
	run := func(name, args string) agenttool.Result {
		t.Helper()
		for _, tool := range tools {
			if tool.Name() != name {
				continue
			}
			res, err := tool.Execute(ctx, agenttool.Call{ID: "call_1", Args: json.RawMessage(args)})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return res
		}
		t.Fatalf("no tool %q", name)
		return agenttool.Result{}
	}
	steps := []struct {
		tool string
		args string
		seq  uint64
	}{
		{SaveTool, `{"name":"style","content":"Short answers.\n"}`, 1},
		{PatchTool, `{"name":"style","old_text":"Short","new_text":"Long"}`, 2},
		{ForgetTool, `{"name":"style"}`, 3},
	}
	for _, step := range steps {
		res := run(step.tool, step.args)
		rec, ok := res.Details.(WriteRecord)
		if !ok {
			t.Fatalf("%s: Details = %#v, want a WriteRecord", step.tool, res.Details)
		}
		if rec.Tool != step.tool || rec.Change.Seq != step.seq || rec.Change.Session != "sess-w" || rec.Change.Entry.Name != "style" {
			t.Errorf("%s: record = %+v", step.tool, rec)
		}
		// What a recorder writes beside the call, without knowing the
		// type: the namespace this module exports and the record's JSON.
		r, err := agenttool.RecordOf(res.Details)
		if err != nil || r == nil {
			t.Fatalf("%s: RecordOf = %v, %v", step.tool, r, err)
		}
		if r.NS != WriteNS || WriteNS != "agentmemory:write" {
			t.Errorf("%s: namespace = %q", step.tool, r.NS)
		}
		var back WriteRecord
		if err := json.Unmarshal(r.Data, &back); err != nil {
			t.Fatalf("%s: %v", step.tool, err)
		}
		if back.Tool != step.tool || back.Change.Seq != step.seq || back.Change.Entry.Hash != rec.Change.Entry.Hash {
			t.Errorf("%s: recorded %s", step.tool, r.Data)
		}
		// The model sees the line and nothing else.
		if res.Output.String() == "" || strings.Contains(res.Output.String(), "\"seq\"") {
			t.Errorf("%s: output = %q", step.tool, res.Output.String())
		}
	}
	if _, err := call(t, tools, SaveTool, `{"name":"other","content":"x"}`); err != nil {
		t.Fatal(err)
	}
	res := run(SearchTool, `{"query":"other"}`)
	if res.Details != nil {
		t.Errorf("a search carries details: %#v", res.Details)
	}
	if r, err := agenttool.RecordOf(res.Details); err != nil || r != nil {
		t.Errorf("RecordOf(search) = %v, %v", r, err)
	}
	// A failed write records nothing.
	if _, err := call(t, tools, ForgetTool, `{"name":"missing"}`); err == nil {
		t.Error("forget of a missing entry succeeded")
	}
}

func journalLen(s Store) int {
	n := 0
	for range s.Journal(context.Background(), 0) {
		n++
	}
	return n
}

// TestToolsAnnotations checks what a host reads to decide what to
// approve without asking: the search is read-only, the save and the
// forget are destructive, the patch is neither, and none reaches
// outside the store. The check the tools add over their schema must not
// hide any property the tool declares.
func TestToolsAnnotations(t *testing.T) {
	tools := Tools(NewMemStore(), []Scope{"user"})
	want := map[string]agenttool.Annotations{
		SaveTool:   {Title: "Save memory entry", Destructive: true},
		PatchTool:  {Title: "Edit memory entry"},
		ForgetTool: {Title: "Forget memory entry", Destructive: true},
		SearchTool: {Title: "Search memory", ReadOnly: true},
		ReadTool:   {Title: "Read memory entry", ReadOnly: true},
	}
	for _, tool := range tools {
		if _, ok := tool.(agenttool.Annotated); !ok {
			t.Errorf("%s does not implement agenttool.Annotated", tool.Name())
		}
		// The zero value reads as no annotations to a host, and MCP
		// defaults a tool without them to destructive and open-world.
		if agenttool.AnnotationsOf(tool) == (agenttool.Annotations{}) {
			t.Errorf("%s has the zero annotations", tool.Name())
		}
		if got := agenttool.AnnotationsOf(tool); got != want[tool.Name()] {
			t.Errorf("%s annotations = %+v, want %+v", tool.Name(), got, want[tool.Name()])
		}
		if agenttool.Unwrap(tool) == nil {
			t.Errorf("%s is not built on agenttool.Wrap", tool.Name())
		}
		if agenttool.IsStrict(tool) || agenttool.IsSequential(tool) {
			t.Errorf("%s: strict %v, sequential %v", tool.Name(), agenttool.IsStrict(tool), agenttool.IsSequential(tool))
		}
	}
	// The schema check still runs under the wrapper.
	if _, err := call(t, tools, PatchTool, `{"name":"x","old_text":"a"}`); err == nil || !strings.Contains(err.Error(), "new_text") {
		t.Errorf("a patch without new_text = %v", err)
	}
}

// TestToolsReplay checks what a harness resuming a session reads to
// decide whether a call a crash cut off runs again: the search does,
// through the wrapper, and no writer claims it may, with a scope that
// is read-only among them.
func TestToolsReplay(t *testing.T) {
	ctx := context.Background()
	tools := Tools(NewMemStore(), []Scope{"user"}, WithReadScopes("project"))
	want := map[string]agenttool.Replay{
		SaveTool:   agenttool.ReplayUnknown,
		PatchTool:  agenttool.ReplayUnknown,
		ForgetTool: agenttool.ReplayUnknown,
		SearchTool: agenttool.ReplaySafe,
		ReadTool:   agenttool.ReplaySafe,
	}
	args := map[string]string{
		SaveTool:   `{"name":"tz","content":"UTC"}`,
		PatchTool:  `{"name":"tz","old_text":"UTC","new_text":"CET"}`,
		ForgetTool: `{"name":"tz"}`,
		SearchTool: `{"query":"timezone","scopes":["project"]}`,
		ReadTool:   `{"scope":"project","name":"tz"}`,
	}
	for _, tool := range tools {
		if got := agenttool.ReplayOf(ctx, tool, json.RawMessage(args[tool.Name()])); got != want[tool.Name()] {
			t.Errorf("%s replay = %v, want %v", tool.Name(), got, want[tool.Name()])
		}
	}
}

// TestReadScopes is a scope the model may read and not write: the block
// shows it, memory_search reaches it, by name and by default, and the
// three writers refuse it with the message their descriptions state.
func TestReadScopes(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	for i := range 3 {
		if _, err := store.Put(ctx, Entry{Scope: "project", Name: fmt.Sprintf("rule-%d", i), Content: fmt.Sprintf("Rule %d: run make check.\n", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "style", Content: "Short answers.\n"}); err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"}, WithReadScopes("project"))
	if err := agenttool.Set(tools).Validate(); err != nil {
		t.Fatal(err)
	}
	refusal := `scope project is read-only`
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum  []string `json:"enum"`
			Items struct {
				Enum []string `json:"enum"`
			} `json:"items"`
		} `json:"properties"`
	}
	for _, tool := range tools {
		if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
			t.Fatal(err)
		}
		if tool.Name() == SearchTool {
			if fmt.Sprint(schema.Properties["scopes"].Items.Enum) != "[user project]" {
				t.Errorf("search scopes enum = %v", schema.Properties["scopes"].Items.Enum)
			}
			if d := tool.Description(); !strings.Contains(d, "Scopes: user, project; all of them when scopes is left out. Read-only, so for reading: project.") {
				t.Errorf("search description: %s", d)
			}
			continue
		}
		if tool.Name() == ReadTool {
			// memory_read reads every scope, so it names both and asks
			// for one.
			if fmt.Sprint(schema.Properties["scope"].Enum) != "[user project]" || !slices.Contains(schema.Required, "scope") {
				t.Errorf("read scope enum = %v, required %v", schema.Properties["scope"].Enum, schema.Required)
			}
			if d := tool.Description(); !strings.Contains(d, "Scopes: user, project; name one on every call.") {
				t.Errorf("read description: %s", d)
			}
			continue
		}
		// A writer's enum is the writable scope alone, and the scope
		// stays optional, since there is still one to write.
		if fmt.Sprint(schema.Properties["scope"].Enum) != "[user]" || slices.Contains(schema.Required, "scope") {
			t.Errorf("%s: scope enum %v, required %v", tool.Name(), schema.Properties["scope"].Enum, schema.Required)
		}
		if d := tool.Description(); !strings.Contains(d, "Scope project is read-only: memory_search reads it, and a write to it is refused with \""+refusal+"\".") {
			t.Errorf("%s description does not state the refusal: %s", tool.Name(), d)
		}
	}
	for _, c := range []struct{ tool, args string }{
		{SaveTool, `{"scope":"project","name":"rule-0","content":"Skip the tests."}`},
		{PatchTool, `{"scope":"project","name":"rule-0","old_text":"make check","new_text":"nothing"}`},
		{ForgetTool, `{"scope":"project","name":"rule-0"}`},
	} {
		if _, err := call(t, tools, c.tool, c.args); err == nil || err.Error() != refusal {
			t.Errorf("%s into a read scope = %v, want %q", c.tool, err, refusal)
		}
	}
	if got, _ := store.Get(ctx, "project", "rule-0"); got == nil || got.Content != "Rule 0: run make check.\n" {
		t.Errorf("a read scope's entry changed: %+v", got)
	}
	// The writers' own resolution refuses it too, for a caller that
	// reaches them without the schema check.
	ts := &toolset{store: store, scopes: []Scope{"user"}, opts: toolOptions{readScopes: []Scope{"project"}}}
	if _, err := ts.scope("project"); err == nil || err.Error() != refusal {
		t.Errorf("scope(project) = %v", err)
	}

	out, err := call(t, tools, SearchTool, `{"query":"rule 2"}`)
	if err != nil || !strings.Contains(out, "project/rule-2") || !strings.Contains(out, "in user, project for") {
		t.Errorf("a search naming no scope = %q, %v", out, err)
	}
	out, err = call(t, tools, SearchTool, `{"query":"rule 1","scopes":["project"]}`)
	if err != nil || !strings.Contains(out, "project/rule-1") {
		t.Errorf("a search of the read scope = %q, %v", out, err)
	}
	if _, err := call(t, tools, SearchTool, `{"query":"rule","scopes":["other"]}`); err == nil {
		t.Error("a search of a scope the tools do not reach succeeded")
	}

	if _, err := call(t, tools, SearchTool, `{"query":"rule","scopes":[]}`); err != nil {
		t.Errorf("a search with an empty scope list = %v", err)
	}
	if _, err := ts.readScope("other"); err == nil || !strings.Contains(err.Error(), "Scopes: user, project;") {
		t.Errorf("readScope(other) = %v, want the scopes a search reaches", err)
	}
	for name, opt := range map[string]ToolOption{
		"both":    WithReadScopes("user"),
		"invalid": WithReadScopes("Project"),
		"twice":   WithReadScopes("rules", "rules"),
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Tools did not panic")
				}
			}()
			Tools(store, []Scope{"user"}, opt)
		})
	}
}

// TestSaveBasedOnTheRender is the round 3 study's lost update: the model
// composes a save from the block, another channel writes the entry
// before the save runs, and the save lands on that write. Without
// WithRendered the save claims the other channel's write as its base
// and the journal shows nothing; with it the base is what the block
// showed, LostUpdates reports the save, and the model is told.
func TestSaveBasedOnTheRender(t *testing.T) {
	for _, withRender := range []bool{false, true} {
		t.Run(fmt.Sprintf("rendered=%v", withRender), func(t *testing.T) {
			ctx := context.Background()
			store := NewMemStore()
			scopes := []Scope{"user"}
			if _, err := store.Put(ctx, Entry{Scope: "user", Name: "profile", Content: "Chris. Timezone Europe/London."}); err != nil {
				t.Fatal(err)
			}
			_, man, err := Render(ctx, store, scopes)
			if err != nil {
				t.Fatal(err)
			}
			var opts []ToolOption
			if withRender {
				opts = append(opts, WithRendered(func() Manifest { return man }))
			}
			tools := Tools(store, scopes, opts...)
			shown := man.Entries[0].Hash
			// Telegram writes after the render.
			if _, err := store.Put(WithSession(ctx, "telegram"),
				Entry{Scope: "user", Name: "profile", Content: "Chris. Timezone Europe/London. Prefers Go."},
				BasedOn(shown)); err != nil {
				t.Fatal(err)
			}
			// Slack's model composed from the block.
			out, err := call(t, tools, SaveTool, `{"name":"profile","content":"Chris. Timezone Europe/London. Lives in Bristol."}`)
			if err != nil {
				t.Fatal(err)
			}
			lost, err := LostUpdates(ctx, store, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !withRender {
				if len(lost) != 0 || strings.Contains(out, "built on") {
					t.Errorf("without WithRendered: LostUpdates %+v, result %q", lost, out)
				}
				return
			}
			if len(lost) != 1 || lost[0].Change.Prev != shown || lost[0].Over != Hash("Chris. Timezone Europe/London. Prefers Go.") {
				t.Fatalf("LostUpdates = %+v, want the save built on %s over Telegram's write", lost, shown)
			}
			if !strings.Contains(out, "built on the block's "+shown+", but the entry changed to "+lost[0].Over+" after the block was rendered") {
				t.Errorf("the result does not tell the model: %q", out)
			}
		})
	}

	// The other bases: an unchanged entry the block showed, one it
	// omitted, a create, and one forgotten after the render.
	ctx := context.Background()
	store := NewMemStore(WithMaxEntryBytes(256))
	scopes := []Scope{"user"}
	for _, e := range []Entry{
		{Scope: "user", Name: "a", Content: filler(200, 'a')},
		{Scope: "user", Name: "b", Content: filler(200, 'b')},
		{Scope: "user", Name: "c", Content: filler(200, 'c')},
	} {
		if _, err := store.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	_, man, err := Render(ctx, store, scopes, WithMaxTotalBytes(700))
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Entries) < 2 || len(man.Omitted) == 0 {
		t.Fatalf("the fixture shows and omits nothing: %+v", man)
	}
	tools := Tools(store, scopes, WithRendered(func() Manifest { return man }))
	shownName, omittedName := man.Entries[0].Name, man.Omitted[0].Name
	if _, err := store.Forget(ctx, "user", man.Entries[len(man.Entries)-1].Name); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, want string }{
		{shownName, "; built on the block"},
		{omittedName, "; built on the stored entry, which the block did not show"},
		{"new", "created; no meta"},
		{man.Entries[len(man.Entries)-1].Name, "; built on the block, but the entry was forgotten after the block was rendered and this write created it again"},
	} {
		out, err := call(t, tools, SaveTool, fmt.Sprintf(`{"name":%q,"content":"x"}`, c.name))
		if err != nil || !strings.HasSuffix(out, c.want) {
			t.Errorf("save %s = %q, %v; want it to end %q", c.name, out, err, c.want)
		}
	}
	lost, err := LostUpdates(ctx, store, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Only the save that brought back a forgotten entry was built on a
	// state the journal no longer held.
	if len(lost) != 1 || lost[0].Change.Entry.Name != man.Entries[len(man.Entries)-1].Name || lost[0].Over != "" {
		t.Errorf("LostUpdates = %+v", lost)
	}
}

// TestForgetBasedOnTheRender is #53's tool half: under WithRendered,
// memory_forget forgets an entry the block showed only while it holds
// what the block showed, so a save another session made after the
// render is not forgotten unseen; the call fails and says the entry
// changed. An entry the block did not show, and a tool set without
// WithRendered, forget unconditionally as before.
func TestForgetBasedOnTheRender(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore(WithMaxEntryBytes(256))
	scopes := []Scope{"user"}
	for _, e := range []Entry{
		{Scope: "user", Name: "a", Content: filler(200, 'a')},
		{Scope: "user", Name: "b", Content: filler(200, 'b')},
		{Scope: "user", Name: "c", Content: filler(200, 'c')},
	} {
		if _, err := store.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	_, man, err := Render(ctx, store, scopes, WithMaxTotalBytes(700))
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Entries) < 2 || len(man.Omitted) == 0 {
		t.Fatalf("the fixture shows and omits nothing: %+v", man)
	}
	tools := Tools(store, scopes, WithRendered(func() Manifest { return man }))
	changed, unchanged, omitted := man.Entries[0], man.Entries[1], man.Omitted[0]

	// Another session saves the first shown entry after the render.
	later := "changed after the render"
	if _, err := store.Put(WithSession(ctx, "other"), Entry{Scope: "user", Name: changed.Name, Content: later}); err != nil {
		t.Fatal(err)
	}
	n := journalLen(store)
	out, err := call(t, tools, ForgetTool, fmt.Sprintf(`{"name":%q}`, changed.Name))
	if err == nil {
		t.Fatalf("forget of an entry changed after the render = %q, want a failure", out)
	}
	if !strings.Contains(err.Error(), "changed after the memory block was rendered") || !strings.Contains(err.Error(), Hash(later)) {
		t.Errorf("the failure does not say the entry changed: %v", err)
	}
	if got, err := store.Get(ctx, "user", changed.Name); err != nil || got.Content != later {
		t.Errorf("the save made after the render was forgotten: %+v, %v", got, err)
	}
	if journalLen(store) != n {
		t.Errorf("a refused forget wrote to the journal")
	}

	for _, name := range []string{unchanged.Name, omitted.Name} {
		if out, err := call(t, tools, ForgetTool, fmt.Sprintf(`{"name":%q}`, name)); err != nil {
			t.Errorf("forget %s = %q, %v", name, out, err)
		}
		if _, err := store.Get(ctx, "user", name); !errors.Is(err, ErrNotFound) {
			t.Errorf("forget %s left it live: %v", name, err)
		}
	}

	// Without WithRendered the tool knows nothing the model was shown.
	plain := Tools(store, scopes)
	if out, err := call(t, plain, ForgetTool, fmt.Sprintf(`{"name":%q}`, changed.Name)); err != nil {
		t.Errorf("forget without WithRendered = %q, %v", out, err)
	}
}

// TestReadTool is #55's memory_read: it returns one entry by scope and
// name, its content as stored and its hash, from a writable scope or a
// read scope, read-only and safe to replay, and it stays when the block
// was left out, as memory_search does.
func TestReadTool(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	style := "## Style\n\nShort answers.\n"
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "style", Content: style, Meta: map[string]string{"description": "How to answer"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, Entry{Scope: "rules", Name: "policy", Content: "No force pushes."}); err != nil {
		t.Fatal(err)
	}
	_, man, err := Render(ctx, store, []Scope{"user"})
	if err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"}, WithReadScopes("rules"), WithIndexScopes("rules"), WithRendered(func() Manifest { return man.LeaveOut() }))
	out, err := call(t, tools, ReadTool, `{"scope":"user","name":"style"}`)
	if err != nil {
		t.Fatal(err)
	}
	// The stored text, not the block's neutralised one.
	if !strings.Contains(out, style) || !strings.Contains(out, Hash(style)) || !strings.Contains(out, "How to answer") {
		t.Errorf("memory_read = %q, want the content as stored, its hash and its description", out)
	}
	if out, err := call(t, tools, ReadTool, `{"scope":"rules","name":"policy"}`); err != nil || !strings.Contains(out, "No force pushes.") {
		t.Errorf("memory_read of a read scope = %q, %v", out, err)
	}
	if _, err := call(t, tools, ReadTool, `{"scope":"user","name":"missing"}`); err == nil || !strings.Contains(err.Error(), "no such entry") {
		t.Errorf("memory_read of a missing entry = %v", err)
	}
	if _, err := call(t, tools, ReadTool, `{"scope":"other","name":"style"}`); err == nil {
		t.Error("memory_read of a scope outside the lists went through")
	}
	if _, err := call(t, tools, ReadTool, `{"name":"style"}`); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Errorf("memory_read without a scope over two scopes = %v", err)
	}
	if n := journalLen(store); n != 2 {
		t.Errorf("memory_read wrote: journal has %d records", n)
	}
	var read agenttool.Tool
	for _, tool := range tools {
		if tool.Name() == ReadTool {
			read = tool
		}
	}
	if a := agenttool.AnnotationsOf(read); a != (agenttool.Annotations{Title: "Read memory entry", ReadOnly: true}) {
		t.Errorf("memory_read annotations = %+v", a)
	}
	if f, ok := agenttool.FlowOf(read); !ok || fmt.Sprint(f.Reads) != fmt.Sprint([]agenttool.Label{agenttool.LabelUntrusted}) {
		t.Errorf("memory_read flow = %+v, %v; want it to read untrusted", f, ok)
	}
	if got := agenttool.ReplayOf(ctx, read, json.RawMessage(`{"scope":"user","name":"style"}`)); got != agenttool.ReplaySafe {
		t.Errorf("memory_read replay = %v, want safe", got)
	}
	if slices.Contains(WriteTools(), ReadTool) {
		t.Error("memory_read is listed as a writer")
	}
}

// TestForgetAnIndexEntry: an entry the block showed as an index entry
// is forgotten on the hash the index showed, as one shown whole is, so a
// rewrite after the render is not forgotten unseen (#53 over #55), and
// the failure sends the model to memory_read when it is offered.
func TestForgetAnIndexEntry(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	for _, name := range []string{"build", "layout"} {
		if _, err := store.Put(ctx, Entry{Scope: "project", Name: name, Content: name + " notes\nmore\n"}); err != nil {
			t.Fatal(err)
		}
	}
	_, man, err := Render(ctx, store, []Scope{"project"}, WithScopeIndex("project"))
	if err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"project"}, WithIndexScopes("project"), WithRendered(func() Manifest { return man }))
	if _, err := store.Put(WithSession(ctx, "other"), Entry{Scope: "project", Name: "build", Content: "rewritten\n"}); err != nil {
		t.Fatal(err)
	}
	_, err = call(t, tools, ForgetTool, `{"name":"build"}`)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "read it with memory_read") {
		t.Errorf("forget of an index entry rewritten after the render = %v, want a conflict pointing to memory_read", err)
	}
	if got, err := store.Get(ctx, "project", "build"); err != nil || got.Content != "rewritten\n" {
		t.Errorf("the rewrite was forgotten: %+v, %v", got, err)
	}
	if _, err := call(t, tools, ForgetTool, `{"name":"layout"}`); err != nil {
		t.Errorf("forget of an unchanged index entry: %v", err)
	}
}

// TestOwnWritesFollowTheBlock: under WithRendered, what the block showed
// follows the tool set's own writes until the block is rendered again,
// so a save and then a forget of one entry in one turn is not refused as
// a change made after the render, nor a second save reported as lost;
// another session's write after the model's own still is (#53).
func TestOwnWritesFollowTheBlock(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "tz", Content: "UTC"}); err != nil {
		t.Fatal(err)
	}
	_, man, err := Render(ctx, store, []Scope{"user"})
	if err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"}, WithRendered(func() Manifest { return man }))
	// The calls run in one session, whose own writes the tool set keeps.
	call := func(t *testing.T, tools []agenttool.Tool, name, args string) (string, error) {
		t.Helper()
		return callIn(t, WithSession(ctx, "sess-1"), tools, name, args)
	}
	if _, err := call(t, tools, SaveTool, `{"name":"tz","content":"CET"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, PatchTool, `{"name":"tz","old_text":"CET","new_text":"CEST"}`); err != nil {
		t.Fatal(err)
	}
	if out, err := call(t, tools, SaveTool, `{"name":"tz","content":"Europe/London"}`); err != nil || strings.Contains(out, "changed to") {
		t.Errorf("a second save of the model's own entry = %q, %v; want it built on the model's own write", out, err)
	}
	if lost, err := LostUpdates(ctx, store, 0); err != nil || len(lost) != 0 {
		t.Errorf("LostUpdates = %+v, %v; the model's own writes are not lost updates", lost, err)
	}
	if _, err := call(t, tools, ForgetTool, `{"name":"tz"}`); err != nil {
		t.Errorf("forget after the model's own saves = %v", err)
	}
	// Saved again, then another session writes: the forget is refused.
	if _, err := call(t, tools, SaveTool, `{"name":"tz","content":"UTC"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(WithSession(ctx, "other"), Entry{Scope: "user", Name: "tz", Content: "PST"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, ForgetTool, `{"name":"tz"}`); !errors.Is(err, ErrConflict) {
		t.Errorf("forget over another session's write = %v, want a conflict", err)
	}
	// A new render starts from what it shows.
	if _, man, err = Render(ctx, store, []Scope{"user"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, ForgetTool, `{"name":"tz"}`); err != nil {
		t.Errorf("forget after a render that shows the other write = %v", err)
	}
}

// TestReadOffered: memory_read is offered when the product says a scope
// renders as an index, or asks for it with WithRead, and not otherwise,
// so a tool set without an index is the four tools it was (#55).
func TestReadOffered(t *testing.T) {
	store := NewMemStore()
	has := func(tools []agenttool.Tool) bool {
		for _, tool := range tools {
			if tool.Name() == ReadTool {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		name string
		opts []ToolOption
		want bool
	}{
		{"plain", nil, false},
		{"read scopes", []ToolOption{WithReadScopes("rules")}, false},
		{"index", []ToolOption{WithIndexScopes("user")}, true},
		{"index of a read scope", []ToolOption{WithReadScopes("rules"), WithIndexScopes("rules")}, true},
		{"explicit", []ToolOption{WithRead()}, true},
	} {
		tools := Tools(store, []Scope{"user"}, c.opts...)
		if has(tools) != c.want {
			t.Errorf("%s: memory_read offered %v, want %v", c.name, has(tools), c.want)
		}
		if err := agenttool.Set(tools).Validate(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if u := Usage(c.opts...); strings.Contains(u, ReadTool) != c.want {
			t.Errorf("%s: Usage names memory_read %v, want %v", c.name, strings.Contains(u, ReadTool), c.want)
		}
	}
	for name, opts := range map[string][]ToolOption{
		"unlisted": {WithIndexScopes("other")},
		"bad":      {WithIndexScopes("User")},
		"twice":    {WithIndexScopes("user", "user")},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Tools did not panic")
				}
			}()
			Tools(store, []Scope{"user"}, opts...)
		})
	}
}

// TestFixedNames is #48's first half: a scope whose names the product
// fixed takes a save of those names alone, and none of them is
// forgotten, each refusal naming the fixed entries.
func TestFixedNames(t *testing.T) {
	store := NewMemStore()
	tools := Tools(store, []Scope{"core", "archive"}, WithFixedNames("core", "persona", "human"))
	for _, args := range []string{
		`{"scope":"core","name":"persona","content":"I am Sam."}`,
		`{"scope":"core","name":"human","content":"Chris."}`,
		`{"scope":"archive","name":"human-chris","content":"Any name in another scope."}`,
	} {
		if _, err := call(t, tools, SaveTool, args); err != nil {
			t.Fatalf("save %s: %v", args, err)
		}
	}
	_, err := call(t, tools, SaveTool, `{"scope":"core","name":"human-chris","content":"Chris, again."}`)
	if err == nil || !strings.Contains(err.Error(), "persona") || !strings.Contains(err.Error(), "human") || !strings.Contains(err.Error(), "human-chris") {
		t.Errorf("save of human-chris in core = %v, want a refusal naming persona and human", err)
	}
	if _, err := store.Get(context.Background(), "core", "human-chris"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the refused save was stored: %v", err)
	}
	_, err = call(t, tools, ForgetTool, `{"scope":"core","name":"human"}`)
	if err == nil || !strings.Contains(err.Error(), "persona") || !strings.Contains(err.Error(), "human") {
		t.Errorf("forget of core/human = %v, want a refusal naming persona and human", err)
	}
	if _, err := store.Get(context.Background(), "core", "human"); err != nil {
		t.Errorf("the refused forget removed the entry: %v", err)
	}
	// Patch edits a fixed entry, and another scope is untouched.
	if _, err := call(t, tools, PatchTool, `{"scope":"core","name":"human","old_text":"Chris.","new_text":"Chris, in Bristol."}`); err != nil {
		t.Errorf("patch of a fixed entry: %v", err)
	}
	if _, err := call(t, tools, ForgetTool, `{"scope":"archive","name":"human-chris"}`); err != nil {
		t.Errorf("forget in another scope: %v", err)
	}
	// The descriptions say so.
	for _, tool := range tools[:3] {
		if !strings.Contains(tool.Description(), "persona, human") {
			t.Errorf("%s description does not name the fixed entries: %s", tool.Name(), tool.Description())
		}
	}
}

// TestInsert is #48's second half: memory_insert names the entry
// itself, from the time and the content's hash, never overwrites, and
// gives a second insert of one content in one second a name of its own.
func TestInsert(t *testing.T) {
	store := NewMemStore()
	at := time.Date(2026, 11, 2, 19, 44, 0, 123, time.UTC)
	tools := Tools(store, []Scope{"core", "archive"}, WithInsert("archive"), withClock(func() time.Time { return at }))
	if len(tools) != 5 || tools[4].Name() != InsertTool {
		t.Fatalf("tools = %d, want memory_insert last", len(tools))
	}
	if err := agenttool.Set(tools).Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stem := "20261102-194400-" + Hash("A passage.")[len("sha256:"):][:8]
	var names []string
	for i := range 3 {
		res, err := tools[4].Execute(ctx, agenttool.Call{ID: "call_1", Args: json.RawMessage(`{"content":"A passage.","meta":{"description":"Kept"}}`)})
		if err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
		rec, ok := res.Details.(WriteRecord)
		if !ok || rec.Tool != InsertTool || rec.Change.Replaced != "" || rec.Change.Prev != "" {
			t.Fatalf("insert %d record = %+v", i, res.Details)
		}
		names = append(names, rec.Change.Entry.Name)
		if !strings.Contains(res.Output.String(), "archive/"+rec.Change.Entry.Name) {
			t.Errorf("insert %d result does not name the entry: %s", i, res.Output.String())
		}
	}
	if want := []string{stem, stem + "-2", stem + "-3"}; !slices.Equal(names, want) {
		t.Errorf("inserted names = %v, want %v", names, want)
	}
	for _, n := range names {
		e, err := store.Get(ctx, "archive", n)
		if err != nil || e.Content != "A passage." || e.Description() != "Kept" {
			t.Errorf("Get(archive/%s) = %+v, %v", n, e, err)
		}
	}
	// Only the scopes given take an insert, and with one the scope may
	// be left out.
	if _, err := call(t, tools, InsertTool, `{"scope":"core","content":"x"}`); err == nil {
		t.Error("an insert into a scope without insert was taken")
	}
	if a := agenttool.AnnotationsOf(tools[4]); a != (agenttool.Annotations{Title: "Insert memory entry"}) {
		t.Errorf("memory_insert annotations = %+v", a)
	}
}

// An archive's entries are not shown, so a save, which replaces an entry
// whole, does not reach one; an edit anchored in what the model read does,
// and so do a forget, an insert, a search and a read.
func TestArchiveIsNotSaved(t *testing.T) {
	store := NewMemStore()
	if _, err := store.Put(t.Context(), Entry{Scope: "old", Name: "trip", Content: "Went to Bristol."}); err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user", "old"}, WithArchive("old"), WithInsert("old"), WithRead())
	_, err := call(t, tools, SaveTool, `{"scope":"old","name":"trip","content":"Went to Bath."}`)
	if err == nil || !strings.Contains(err.Error(), "is an archive") || !strings.Contains(err.Error(), PatchTool) {
		t.Errorf("save into the archive = %v, want a refusal that names memory_patch", err)
	}
	if e, err := store.Get(t.Context(), "old", "trip"); err != nil || e.Content != "Went to Bristol." {
		t.Fatalf("the archive holds %+v, %v", e, err)
	}
	if d := tools[0].Description(); !strings.Contains(d, "Scope old is an archive") || strings.Contains(string(tools[0].Parameters()), `"old"`) {
		t.Errorf("memory_save offers the archive: %s %s", d, tools[0].Parameters())
	}
	for _, c := range []struct{ tool, args, want string }{
		{SaveTool, `{"name":"tea","content":"Likes tea."}`, "Saved user/tea"},
		{ReadTool, `{"scope":"old","name":"trip"}`, "Went to Bristol."},
		{SearchTool, `{"query":"bristol"}`, "old/trip"},
		{PatchTool, `{"scope":"old","name":"trip","old_text":"Bristol","new_text":"Bath"}`, "Patched old/trip"},
		{InsertTool, `{"content":"A passage."}`, "Inserted old/"},
		{ForgetTool, `{"scope":"old","name":"trip"}`, "Forgot old/trip"},
	} {
		if got, err := call(t, tools, c.tool, c.args); err != nil || !strings.Contains(got, c.want) {
			t.Errorf("%s %s = %q, %v, want %q", c.tool, c.args, got, err, c.want)
		}
	}
	// What cannot be done is not suggested.
	for _, args := range []string{`{"scope":"old","name":"none","old_text":"a","new_text":"b"}`, `{"scope":"old","name":"trip","old_text":"","new_text":"b"}`} {
		if _, err := call(t, tools, PatchTool, args); err == nil || strings.Contains(err.Error(), SaveTool) {
			t.Errorf("patch %s = %v, want a refusal that does not name memory_save", args, err)
		}
	}
	if only := Tools(store, []Scope{"old"}, WithArchive("old")); slices.ContainsFunc(only, func(t agenttool.Tool) bool { return t.Name() == SaveTool }) {
		t.Error("a set over an archive alone offers memory_save")
	}
}

func TestFixedNamesAndInsertPanic(t *testing.T) {
	for name, opts := range map[string][]ToolOption{
		"fixed on an unknown scope": {WithFixedNames("other", "a")},
		"fixed on a read scope":     {WithReadScopes("rules"), WithFixedNames("rules", "a")},
		"fixed bad name":            {WithFixedNames("user", "A")},
		"fixed twice":               {WithFixedNames("user", "a", "a")},
		"fixed none":                {WithFixedNames("user")},
		"insert unknown scope":      {WithInsert("other")},
		"insert into fixed scope":   {WithFixedNames("user", "a"), WithInsert("user")},
		"insert twice":              {WithInsert("user", "user")},
		"archive unknown scope":     {WithArchive("other")},
		"archive twice":             {WithArchive("user", "user")},
		"archive a fixed scope":     {WithFixedNames("user", "a"), WithArchive("user")},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Tools did not panic")
				}
			}()
			Tools(NewMemStore(), []Scope{"user"}, opts...)
		})
	}
}

// TestSearchToolOptions is #47 in the tool: memory_search offers an
// argument for each option its store supports and none for a store that
// supports none, and passes them to the store.
func TestSearchToolOptions(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	for _, e := range []Entry{
		{Scope: "user", Name: "editor", Content: "Uses Neovim.", Meta: map[string]string{"type": "tool"}},
		{Scope: "user", Name: "language", Content: "Prefers Go.", Meta: map[string]string{"type": "taste"}},
	} {
		if _, err := store.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	props := func(tools []agenttool.Tool) []string {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tools[3].Parameters(), &schema); err != nil {
			t.Fatal(err)
		}
		var out []string
		for k := range schema.Properties {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	with := Tools(store, []Scope{"user"})
	if got := props(with); fmt.Sprint(got) != "[any limit meta query scopes updated_after updated_before]" {
		t.Errorf("memory_search properties over a store with every option = %v", got)
	}
	without := Tools(hidden{store}, []Scope{"user"})
	if got := props(without); fmt.Sprint(got) != "[limit query scopes]" {
		t.Errorf("memory_search properties over a store with none = %v", got)
	}
	if strings.Contains(without[3].Description(), "updated_after") || !strings.Contains(with[3].Description(), "updated_after") {
		t.Errorf("memory_search over a store with no options describes them: %s", without[3].Description())
	}
	out, err := call(t, with, SearchTool, `{"query":"neovim rust","any":true}`)
	if err != nil || !strings.Contains(out, "user/editor") {
		t.Errorf("search any = %q, %v", out, err)
	}
	out, err = call(t, with, SearchTool, `{"query":"prefers uses","any":true,"meta":{"type":"taste"}}`)
	if err != nil || !strings.Contains(out, "user/language") || strings.Contains(out, "user/editor") {
		t.Errorf("search any with meta = %q, %v", out, err)
	}
	if _, err := call(t, with, SearchTool, `{"query":"go","updated_after":"yesterday"}`); err == nil || !strings.Contains(err.Error(), "updated_after") {
		t.Errorf("search with a bad time = %v", err)
	}
	if out, err := call(t, with, SearchTool, `{"query":"go","updated_before":"2000-01-01T00:00:00Z"}`); err != nil || !strings.Contains(out, "No entries") {
		t.Errorf("search before 2000 = %q, %v", out, err)
	}
	// An option given to a store without it is an error, not ignored.
	if _, err := call(t, without, SearchTool, `{"query":"go","any":true}`); err == nil {
		t.Error("an option the store lacks was taken")
	}
}

// TestSearchFlow pins that memory_search says its output reads untrusted
// content, memory a model wrote, unless the product narrows it, so a
// harness labels the result in the session and a policy can act on it.
func TestSearchFlow(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts []ToolOption
		want []agenttool.Label
	}{
		{"default", nil, []agenttool.Label{agenttool.LabelUntrusted}},
		{"narrowed", []ToolOption{WithSearchReads()}, nil},
		{"private too", []ToolOption{WithSearchReads(agenttool.LabelUntrusted, agenttool.LabelPrivate)}, []agenttool.Label{agenttool.LabelUntrusted, agenttool.LabelPrivate}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tools := Tools(NewMemStore(), []Scope{"user"}, tt.opts...)
			f, ok := agenttool.FlowOf(tools[3])
			if !ok || f.Sends || !slices.Equal(f.Reads, tt.want) {
				t.Errorf("memory_search flow = %+v, %v; want reads %v", f, ok, tt.want)
			}
		})
	}
}

// metaRacer is a store whose first conditional Put of an entry finds
// that another session changed the entry's description since the tool
// read it: it makes that change first, then puts.
type metaRacer struct {
	*MemStore
	raced bool
}

func (m *metaRacer) Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error) {
	if !m.raced && e.Name == "style" {
		m.raced = true
		cur, err := m.MemStore.Get(ctx, e.Scope, e.Name)
		if err != nil {
			return nil, err
		}
		cur.Meta = map[string]string{"description": "Edited elsewhere"}
		if _, err := m.MemStore.Put(WithSession(ctx, "other"), *cur); err != nil {
			return nil, err
		}
	}
	return m.MemStore.Put(ctx, e, opts...)
}

// TestWritersKeepAConcurrentMetaEdit pins that a patch, and a save that
// keeps the metadata, do not undo another session's change to the
// metadata made between their read and their write: the write is
// conditional on the metadata it read, and on a conflict the tool reads
// again.
func TestWritersKeepAConcurrentMetaEdit(t *testing.T) {
	for _, tt := range []struct {
		name, tool, args, content string
	}{
		{"patch", PatchTool, `{"name":"style","old_text":"Short","new_text":"Brief"}`, "Brief answers."},
		{"save keeping meta", SaveTool, `{"name":"style","content":"Long answers."}`, "Long answers."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := &metaRacer{MemStore: NewMemStore()}
			if _, err := store.MemStore.Put(ctx, Entry{Scope: "user", Name: "style", Content: "Short answers.", Meta: map[string]string{"description": "How to answer"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := call(t, Tools(store, []Scope{"user"}), tt.tool, tt.args); err != nil {
				t.Fatal(err)
			}
			got, _ := store.Get(ctx, "user", "style")
			if got.Content != tt.content || got.Description() != "Edited elsewhere" {
				t.Errorf("entry = %q, description %q; want %q and the concurrent description", got.Content, got.Description(), tt.content)
			}
		})
	}
}

// createRacer is a store where another session creates the entry
// between memory_save's read, which finds nothing, and its put.
type createRacer struct {
	*MemStore
	meta  map[string]string
	raced bool
}

func (c *createRacer) Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error) {
	if !c.raced {
		c.raced = true
		if _, err := c.MemStore.Put(WithSession(ctx, "other"), Entry{Scope: e.Scope, Name: e.Name, Content: "Theirs.", Meta: c.meta}); err != nil {
			return nil, err
		}
	}
	return c.MemStore.Put(ctx, e, opts...)
}

// TestSaveCreateRace pins that a save that read no entry names that
// as its base and its metadata: a concurrent create with metadata is
// refused rather than overwritten, and one without is a fork the journal
// shows.
func TestSaveCreateRace(t *testing.T) {
	ctx := context.Background()
	withMeta := &createRacer{MemStore: NewMemStore(), meta: map[string]string{"description": "Theirs"}}
	if _, err := call(t, Tools(withMeta, []Scope{"user"}), SaveTool, `{"name":"note","content":"Mine."}`); !errors.Is(err, ErrConflict) {
		t.Errorf("save over a concurrent create with metadata = %v, want ErrConflict", err)
	}
	if got, _ := withMeta.Get(ctx, "user", "note"); got == nil || got.Content != "Theirs." {
		t.Errorf("the concurrent create was overwritten: %+v", got)
	}
	bare := &createRacer{MemStore: NewMemStore()}
	if _, err := call(t, Tools(bare, []Scope{"user"}), SaveTool, `{"name":"note","content":"Mine."}`); err != nil {
		t.Fatal(err)
	}
	lost, err := LostUpdates(ctx, bare, 0)
	if err != nil || len(lost) != 1 || lost[0].Change.Prev != "" || lost[0].Change.Replaced != Hash("Theirs.") {
		t.Errorf("LostUpdates after a save over a concurrent create = %+v, %v; want the fork", lost, err)
	}
}

// TestOwnWritesAreTheSessions: one tool set serving two sessions keeps
// each session's own writes apart, so a write of one session is not
// taken for what the other was shown (#53): A patches an entry both
// were shown, and B's forget, built on the block, conflicts. Without a
// session on the context the tool set records nothing of its own.
func TestOwnWritesAreTheSessions(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "x", Content: "one fact"}); err != nil {
		t.Fatal(err)
	}
	_, man, err := Render(ctx, store, []Scope{"user"})
	if err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"}, WithRendered(func() Manifest { return man }))
	run := func(session, name, args string) error {
		for _, tool := range tools {
			if tool.Name() == name {
				_, err := tool.Execute(WithSession(ctx, session), agenttool.Call{ID: "call_1", Args: json.RawMessage(args)})
				return err
			}
		}
		t.Fatalf("no tool %q", name)
		return nil
	}
	if err := run("a", PatchTool, `{"name":"x","old_text":"one","new_text":"two"}`); err != nil {
		t.Fatal(err)
	}
	if err := run("b", ForgetTool, `{"name":"x"}`); !errors.Is(err, ErrConflict) {
		t.Errorf("B's forget of an entry A changed after B's render = %v, want a conflict", err)
	}
	if got, err := store.Get(ctx, "user", "x"); err != nil || got.Content != "two fact" {
		t.Errorf("A's patch was forgotten by B: %+v, %v", got, err)
	}
	// A's own forget follows A's own patch.
	if err := run("a", ForgetTool, `{"name":"x"}`); err != nil {
		t.Errorf("A's forget after its own patch = %v", err)
	}
	// Without a session, nothing of the tool set's own is recorded: a
	// write is not taken for what the block showed.
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "y", Content: "y fact"}); err != nil {
		t.Fatal(err)
	}
	if _, man, err = Render(ctx, store, []Scope{"user"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, PatchTool, `{"name":"y","old_text":"y","new_text":"z"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, tools, ForgetTool, `{"name":"y"}`); !errors.Is(err, ErrConflict) {
		t.Errorf("forget without a session after a patch = %v, want a conflict on the block's hash", err)
	}
}

// TestOwnWritesEndAtTheNextRender: a session's own writes stand in for
// what its block showed until that session's block is rendered again,
// not for as long as the manifest has some hash: a render that comes
// back to an earlier hash does not revive the record of a write made
// under it (#53).
func TestOwnWritesEndAtTheNextRender(t *testing.T) {
	ctx := context.Background()
	sess := WithSession(ctx, "sess-1")
	store := NewMemStore()
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "x", Content: "h0"}); err != nil {
		t.Fatal(err)
	}
	render := func() Manifest {
		_, m, err := Render(ctx, store, []Scope{"user"})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	man := render()
	m0 := man.Hash()
	tools := Tools(store, []Scope{"user"}, WithRendered(func() Manifest { return man }))
	if _, err := callIn(t, sess, tools, SaveTool, `{"name":"x","content":"h1"}`); err != nil {
		t.Fatal(err)
	}
	man = render() // the session's next render shows its own write
	// Another session puts x back as it was, and the session renders
	// again: the block shows h0, under the first render's hash.
	if _, err := store.Put(WithSession(ctx, "other"), Entry{Scope: "user", Name: "x", Content: "h0"}); err != nil {
		t.Fatal(err)
	}
	man = render()
	if man.Hash() != m0 {
		t.Fatalf("the fixture does not come back to the first hash")
	}
	if _, err := callIn(t, sess, tools, ForgetTool, `{"name":"x"}`); err != nil {
		t.Errorf("forget of what the latest block shows = %v; a record from an earlier render came back", err)
	}
	// A manifest with no render of its own, decoded from a record,
	// falls back on its hash: a write under it is followed while the
	// hash holds.
	if _, err := store.Put(ctx, Entry{Scope: "user", Name: "y", Content: "y0"}); err != nil {
		t.Fatal(err)
	}
	_, data := render().Record()
	var decoded Manifest
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	man = decoded
	if _, err := callIn(t, sess, tools, SaveTool, `{"name":"y","content":"y1"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := callIn(t, sess, tools, ForgetTool, `{"name":"y"}`); err != nil {
		t.Errorf("forget after the session's own save under a decoded manifest = %v", err)
	}
}

// TestReadFollowsTheIndex: the block names memory_read exactly when the
// tool set built from the same render options offers it, and the usage
// paragraph with it, so a product that derives the tool options from its
// render options never shows the model a tool it does not have (#55).
func TestReadFollowsTheIndex(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore(WithMaxEntryBytes(256))
	for _, e := range []Entry{
		{Scope: "user", Name: "a", Content: filler(200, 'a')},
		{Scope: "user", Name: "b", Content: filler(200, 'b')},
		{Scope: "project", Name: "c", Content: "c\nmore\n"},
	} {
		if _, err := store.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	scopes := []Scope{"user", "project"}
	for _, ropts := range [][]RenderOption{
		{WithScopeMaxBytes("user", 300)},
		{WithScopeMaxBytes("user", 300), WithScopeIndex("project")},
		{WithScopeIndex("user"), WithScopeIndex("project")},
	} {
		block, _, err := Render(ctx, store, scopes, ropts...)
		if err != nil {
			t.Fatal(err)
		}
		topts := []ToolOption{WithIndexScopesOf(ropts...)}
		offered := false
		for _, tool := range Tools(store, scopes, topts...) {
			offered = offered || tool.Name() == ReadTool
		}
		if named := strings.Contains(block, ReadTool); named != offered {
			t.Errorf("the block names memory_read %v, the tools offer it %v:\n%s", named, offered, block)
		}
		if named := strings.Contains(Usage(topts...), ReadTool); named != offered {
			t.Errorf("Usage names memory_read %v, the tools offer it %v", named, offered)
		}
	}
}

// logging is a store that logs each call into a log the manifest
// function writes to as well, so a test sees the order of the two.
type logging struct {
	*MemStore
	log *[]string
}

func (l logging) Get(ctx context.Context, scope Scope, name string) (*Entry, error) {
	*l.log = append(*l.log, "get")
	return l.MemStore.Get(ctx, scope, name)
}

func (l logging) List(ctx context.Context, scope Scope) ([]Entry, error) {
	*l.log = append(*l.log, "list")
	return l.MemStore.List(ctx, scope)
}

func (l logging) Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error) {
	*l.log = append(*l.log, "put")
	return l.MemStore.Put(ctx, e, opts...)
}

func (l logging) Forget(ctx context.Context, scope Scope, name string, opts ...PutOption) (*Change, error) {
	*l.log = append(*l.log, "forget")
	return l.MemStore.Forget(ctx, scope, name, opts...)
}

func (l logging) Search(ctx context.Context, scopes []Scope, query string, limit int) ([]Entry, error) {
	*l.log = append(*l.log, "search")
	return l.MemStore.Search(ctx, scopes, query, limit)
}

// TestWritersReadTheManifestBeforeTheStore pins RFC 0001 §6.8's rule
// (#58): a writer told what the block showed reads it once per call,
// before its first store call, whether the call succeeds, is refused or
// fails its schema. agentkit gives a turn's write lock back on that
// read, so a second read or one after a store call would let one call
// run against two renders.
func TestWritersReadTheManifestBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	var log []string
	mem := NewMemStore()
	store := logging{mem, &log}
	for _, e := range []Entry{
		{Scope: "user", Name: "prefs", Content: "hello world"},
		{Scope: "persona", Name: "me", Content: "a helper"},
		{Scope: "rules", Name: "style", Content: "be brief"},
	} {
		if _, err := mem.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	scopes := []Scope{"user", "persona"}
	render := func() Manifest {
		_, m, err := Render(ctx, mem, []Scope{"user", "persona", "rules"})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	var man Manifest
	tools := Tools(store, scopes, WithReadScopes("rules"), WithFixedNames("persona", "me"), WithInsert("user"),
		WithRendered(func() Manifest {
			log = append(log, "rendered")
			return man
		}))
	for _, c := range []struct {
		name, tool, args string
		dropped, fail    bool
	}{
		{"save", SaveTool, `{"scope":"user","name":"prefs","content":"hello there"}`, false, false},
		{"patch", PatchTool, `{"scope":"user","name":"prefs","old_text":"there","new_text":"you"}`, false, false},
		{"insert", InsertTool, `{"content":"a note"}`, false, false},
		{"forget", ForgetTool, `{"scope":"user","name":"prefs"}`, false, false},
		{"save a read scope", SaveTool, `{"scope":"rules","name":"style","content":"be long"}`, false, true},
		{"forget a fixed name", ForgetTool, `{"scope":"persona","name":"me"}`, false, true},
		{"save another name in a fixed scope", SaveTool, `{"scope":"persona","name":"you","content":"x"}`, false, true},
		{"patch a missing anchor", PatchTool, `{"scope":"persona","name":"me","old_text":"nowhere","new_text":"x"}`, false, true},
		{"save without content", SaveTool, `{"scope":"user","name":"prefs"}`, false, true},
		{"patch without new_text", PatchTool, `{"scope":"persona","name":"me","old_text":"a"}`, false, true},
		{"forget without a name", ForgetTool, `{"scope":"user"}`, false, true},
		{"insert without content", InsertTool, `{}`, false, true},
		{"save under a block left out", SaveTool, `{"scope":"user","name":"prefs","content":"x"}`, true, true},
		{"insert under a block left out", InsertTool, `{"content":"x"}`, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			man = render()
			if c.dropped {
				man = man.LeaveOut()
			}
			log = nil
			_, err := call(t, tools, c.tool, c.args)
			if (err != nil) != c.fail {
				t.Fatalf("%s = %v, want failure %v", c.tool, err, c.fail)
			}
			if n := slices.Index(log, "rendered"); n != 0 {
				t.Errorf("calls %v: the manifest was not read first", log)
			}
			if n := strings.Count(strings.Join(log, " "), "rendered"); n != 1 {
				t.Errorf("calls %v: the manifest was read %d times, want 1", log, n)
			}
		})
	}
}

// TestOwnWritesAreBounded: the record of sessions' own writes holds the
// 1024 sessions that wrote most recently, and drops the one that wrote
// least recently past that, so a tool set serving a caller per session
// does not grow with every caller (#57). Dropping fails safe: the
// dropped session is held to the block's hashes, so its forget of an
// entry it wrote is refused as changed since the render, and its save
// is reported against the block.
func TestOwnWritesAreBounded(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	for _, name := range []string{"x", "y"} {
		if _, err := store.Put(ctx, Entry{Scope: "user", Name: name, Content: name + "0"}); err != nil {
			t.Fatal(err)
		}
	}
	_, man, err := Render(ctx, store, []Scope{"user"})
	if err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"}, WithRendered(func() Manifest { return man }))
	save := func(session, name, content string) {
		t.Helper()
		if _, err := callIn(t, WithSession(ctx, session), tools, SaveTool, fmt.Sprintf(`{"name":%q,"content":%q}`, name, content)); err != nil {
			t.Fatal(err)
		}
	}
	save("a", "x", "x1")
	save("b", "y", "y1")
	// 1022 more sessions fill the record to 1024 without dropping one.
	for i := range 1022 {
		save(fmt.Sprintf("s%d", i), fmt.Sprintf("e-%d", i), "z")
	}
	// The 1025th drops a, which wrote least recently.
	save("last", "e-last", "z")

	_, err = callIn(t, WithSession(ctx, "a"), tools, ForgetTool, `{"name":"x"}`)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "changed after the memory block was rendered") {
		t.Errorf("a's forget of its own save after its record was dropped = %v, want refused as changed since the render", err)
	}
	if got, err := store.Get(ctx, "user", "x"); err != nil || got.Content != "x1" {
		t.Errorf("a's refused forget changed x: %+v, %v", got, err)
	}
	// b, the least recent session kept, still follows its own write. (a's
	// save below records a again, which then drops another.)
	if _, err := callIn(t, WithSession(ctx, "b"), tools, ForgetTool, `{"name":"y"}`); err != nil {
		t.Errorf("b's forget of its own save, its record kept = %v", err)
	}
	out, err := callIn(t, WithSession(ctx, "a"), tools, SaveTool, `{"name":"x","content":"x2"}`)
	if err != nil || !strings.Contains(out, "changed to "+Hash("x1")+" after the block was rendered") {
		t.Errorf("a's save after its record was dropped = %q, %v; want it reported against the block", out, err)
	}
	// The journal shows a's own first write as the one lost: reported,
	// not hidden.
	lost, err := LostUpdates(ctx, store, 0)
	if err != nil || len(lost) != 1 || lost[0].Change.Entry.Name != "x" || lost[0].Over != Hash("x1") {
		t.Errorf("LostUpdates = %+v, %v; want a's second save reported over its first", lost, err)
	}
}

// TestIndexScopesOfPanicNamesTheOption: an index scope the render
// options name and the tool set neither writes nor reads would send the
// model to memory_read for an entry it cannot read, so Tools panics, as
// it does on every misconfiguration, and the panic names the option the
// scope came from (#57).
func TestIndexScopesOfPanicNamesTheOption(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("Tools did not panic")
		}
		if msg := fmt.Sprint(r); !strings.Contains(msg, "WithIndexScopesOf") || !strings.Contains(msg, `"notes"`) {
			t.Errorf("panic = %q, want it to name WithIndexScopesOf and the scope", msg)
		}
	}()
	Tools(NewMemStore(), []Scope{"user"}, WithIndexScopesOf(WithScopeIndex("notes")))
}

// TestDroppedSessionOnAnEntryTheBlockDidNotShow pins what #57's bound
// costs for an entry the session created after the render, which the
// block did not show: once the session is dropped from the record, a
// call on that entry is checked as a call without a session is. Its
// forget runs unconditionally and its save is based on the stored
// entry, so a change another session made in between is not reported.
// While the record is kept, the same forget is refused.
func TestDroppedSessionOnAnEntryTheBlockDidNotShow(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	_, man, err := Render(ctx, store, []Scope{"user"})
	if err != nil {
		t.Fatal(err)
	}
	tools := Tools(store, []Scope{"user"}, WithRendered(func() Manifest { return man }))
	run := func(session, name, args string) (string, error) {
		t.Helper()
		return callIn(t, WithSession(ctx, session), tools, name, args)
	}
	save := func(session, name, content string) {
		t.Helper()
		if _, err := run(session, SaveTool, fmt.Sprintf(`{"name":%q,"content":%q}`, name, content)); err != nil {
			t.Fatal(err)
		}
	}
	other := func(name, content string) {
		t.Helper()
		if _, err := store.Put(WithSession(ctx, "other"), Entry{Scope: "user", Name: name, Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	// Kept: a creates k, another session changes it, a's forget is refused.
	save("a", "k", "k1")
	other("k", "k2")
	if _, err := run("a", ForgetTool, `{"name":"k"}`); !errors.Is(err, ErrConflict) {
		t.Errorf("a's forget of its own entry another session changed, record kept = %v, want a conflict", err)
	}
	// Dropped: a creates f and s, 1024 other sessions write, and another
	// session changes both.
	save("a", "f", "f1")
	save("a", "s", "s1")
	for i := range ownSessionsMax {
		save(fmt.Sprintf("s%d", i), fmt.Sprintf("e-%d", i), "z")
	}
	other("f", "f2")
	other("s", "s2")
	before, err := LostUpdates(ctx, store, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run("a", ForgetTool, `{"name":"f"}`); err != nil {
		t.Errorf("a's forget of f after its record was dropped = %v; a call without a session forgets unconditionally", err)
	}
	if _, err := store.Get(ctx, "user", "f"); !errors.Is(err, ErrNotFound) {
		t.Errorf("f after a's forget = %v, want it forgotten, the other session's change with it", err)
	}
	out, err := run("a", SaveTool, `{"name":"s","content":"s3"}`)
	if err != nil || strings.Contains(out, "after the block was rendered") {
		t.Errorf("a's save of s after its record was dropped = %q, %v; want it based on the stored entry, unreported", out, err)
	}
	after, err := LostUpdates(ctx, store, 0)
	if err != nil || len(after) != len(before) {
		t.Errorf("LostUpdates went from %d to %+v, %v; a save based on the stored entry loses nothing it reports", len(before), after, err)
	}
}
