package agentmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ChristopherDavenport/agenttool"
)

// The tools' names.
const (
	SaveTool   = "memory_save"
	PatchTool  = "memory_patch"
	ForgetTool = "memory_forget"
	SearchTool = "memory_search"
	InsertTool = "memory_insert"
	ReadTool   = "memory_read"
)

// WriteTools returns the names of the tools that write memory:
// memory_save, memory_patch, memory_forget and memory_insert. Every
// tool of [Tools] but memory_search and memory_read is one. A product that leaves the
// block out of a request withholds these from it and refuses a call
// of one, see [CheckWrite].
func WriteTools() []string {
	return []string{SaveTool, PatchTool, ForgetTool, InsertTool}
}

// ErrBlockDropped is the refusal of a write in a request the product
// left the block out of: the model was shown no memory, so a write it
// composed could replace an entry it never saw. The text is what the
// model reads, so it names memory_search, which still reads memory.
var ErrBlockDropped = errors.New("the memory block is not shown this turn, so memory cannot be changed: a write could replace an entry you have not seen; " + SearchTool + " still reads it")

// CheckWrite returns [ErrBlockDropped] for a call of one of the
// [WriteTools] when m records a block left out whole, [Manifest.Dropped],
// and nil for any other call. A product calls it where it decides a
// call, before its policy asks anyone, so a person or a reviewer is
// never asked about a write that will be refused whatever they answer;
// the tools refuse the same call again when it runs, for a call decided
// before the block was left out (see [WithRendered]).
//
// A product that leaves the block out records [Manifest.LeaveOut] of
// the manifest it would have shown, which says so even when the store
// held nothing.
func CheckWrite(m Manifest, tool string) error {
	if m.Dropped() && slices.Contains(WriteTools(), tool) {
		return ErrBlockDropped
	}
	return nil
}

// Defaults for memory_search. A search result is appended to the
// transcript once and stays for the rest of the session, unlike the
// rendered block, so both are low against the render budget.
const (
	// DefaultSearchLimit is how many entries a search returns when the
	// call names no limit.
	DefaultSearchLimit = 5
	// DefaultSearchBytes bounds the content one search result shows;
	// matches past it are listed by name.
	DefaultSearchBytes = 16 << 10
)

// patchAttempts is how many times memory_patch re-reads and re-applies
// an edit whose conditional write lost to another writer.
const patchAttempts = 4

// WriteNS is the namespace a memory write is recorded under, so a
// reader of a session recognises one without knowing the product that
// wrote it. It is [WriteRecord]'s [agenttool.Recordable] namespace.
const WriteNS = "agentmemory:write"

// WriteRecord is what a memory tool knows and the line it returns to
// the model does not: the journal record the write produced, with the
// sequence number it took, the hashes it was built on and replaced, and
// the session it was attributed to. The tools set it as the Details of
// their [agenttool.Result], where it is never sent to the model, and a
// recorder that does not know the type writes it beside the call as a
// namespaced entry, which is what joins a session to the store's
// journal without re-reading a journal that may since have been
// compacted or moved.
type WriteRecord struct {
	// Tool is the tool that made the write.
	Tool string `json:"tool"`
	// Change is the record the store appended.
	Change Change `json:"change"`
}

// RecordNS implements [agenttool.Recordable].
func (WriteRecord) RecordNS() string { return WriteNS }

var _ agenttool.Recordable = WriteRecord{}

// ToolOption configures [Tools].
type ToolOption func(*toolOptions)

type toolOptions struct {
	searchLimit int
	searchBytes int
	rendered    func() Manifest
	readScopes  []Scope
	fixed       map[Scope][]string
	insert      []Scope
	archive     []Scope
	now         func() time.Time

	searchReads    []agenttool.Label
	searchReadsSet bool

	indexScopes []Scope
	indexOf     []Scope
	read        bool
}

// WithSearchLimit sets the number of entries memory_search returns
// when the call names no limit; the default is [DefaultSearchLimit],
// and a value under one means the default.
func WithSearchLimit(n int) ToolOption {
	return func(o *toolOptions) { o.searchLimit = n }
}

// WithSearchBytes sets the most content one memory_search result
// shows; the default is [DefaultSearchBytes], and a value under one
// means the default.
func WithSearchBytes(n int) ToolOption {
	return func(o *toolOptions) { o.searchBytes = n }
}

// WithRendered tells memory_save and memory_forget what the model was
// shown: fn returns the [Manifest] of the render the model is composing
// from, which is the last one the product put in the instructions. A
// save of an entry that manifest holds names the hash the block showed
// as the write's base, through [BasedOn], so a write another session
// made after the render and this save replaced is a record
// [LostUpdates] reports, rather than a base the save claimed by reading
// it. An entry the manifest does not hold, a create or one the block
// omitted, is based on the save's own read, as it is without the
// option. The result line says which base
// the write took, and says so to the model when the entry changed after
// the render.
//
// fn is called once per writer's call, from the goroutine running the
// call, so it must be safe to call while the product renders the next
// turn. A nil fn is the same as no option. The one call comes before
// the call reads or writes the store, whether the call then succeeds,
// is refused or fails its schema, and every check and base of the call
// is taken from what it returned (RFC 0001 §6.8): a product may give a
// turn's write lock back when fn is called. That holds for the tools as
// [Tools] returns them. A host that unwraps one and executes the tool
// inside skips the read, as it skips the schema check, and the call
// then calls fn where it needs it, possibly more than once and after a
// store call. The manifest must be the one the
// model is reading now, as a product that re-renders before every model
// call, in BeforeModelCall, keeps it. Until the session's next render,
// what the block showed it of an entry follows that session's own
// writes, the session being [SessionFrom] the call's context: the model
// knows what it wrote, so a second save of an entry in one turn is built
// on the model's first, and a save then a forget is not refused. Another
// session's write never stands in for what a session was shown. A call
// without a session is held to the manifest's hashes alone. The record
// ends at the session's next render: for a manifest [Render] returned,
// any later render, even one that hashes as an earlier render did; for
// one without a render of its own, decoded from a record or folded, a
// manifest whose hash moved.
//
// The record is kept for the 1024 sessions that wrote through the tool
// set most recently; past that, the session that wrote least recently
// is dropped. The dropped session's calls are then checked as a call
// without a session is. For an entry the block showed that fails safe:
// a forget removes only the state the block showed and a save is based
// on the block, so another session's change is reported or refused as
// it would be, and what the session loses is its own writes. Its next
// save of such an entry it wrote goes through based on the block, says
// in its result that the entry changed after the render, and leaves a
// record [LostUpdates] reports as losing the session's own write; its
// forget of one is refused as changed since the render, and the model
// is told to read the entry and forget it again. For an entry the block
// did not show, one the session created or inserted after the render,
// nothing stands in for what it was shown: a forget is unconditional
// and a save is based on the stored entry, so a change another session
// made to it in between is forgotten or replaced unreported, as it is
// for a call without a session.
//
// memory_forget of an entry the manifest holds, shown whole or as an
// index entry, is conditional on the hash the block showed, through
// [IfHash]: an entry another session changed after the render is not
// forgotten, and the call fails saying so. memory_patch is unchanged:
// its edit is anchored in the stored text, so it merges with a
// concurrent write or fails when the anchor is gone.
//
// When the manifest records a block left out whole, [Manifest.Dropped],
// the model was shown no memory, and every writer, memory_save,
// memory_patch, memory_forget and memory_insert, refuses the call with
// [ErrBlockDropped] before anything else is checked. That is the
// refusal at execution, for a call decided before the block was left
// out; a product refuses the call where it decides it, with
// [CheckWrite], so nobody is asked about it first.
func WithRendered(fn func() Manifest) ToolOption {
	return func(o *toolOptions) { o.rendered = fn }
}

// WithReadScopes gives memory_search scopes the model may read and not
// write, such as project rules a product renders into the block for the
// model to follow and never edit. They join the scopes memory_search
// names in its schema and searches when a call names none, so an entry
// the block omitted from them is reachable as the block says it is;
// memory_save, memory_patch and memory_forget refuse them with "scope
// <name> is read-only", which their descriptions state. [Render] is
// unchanged: a product renders the read scopes beside the others.
//
// A read scope must be kebab-case, given once, and not also one of the
// scopes passed to [Tools]; [Tools] panics otherwise.
func WithReadScopes(scopes ...Scope) ToolOption {
	return func(o *toolOptions) { o.readScopes = append(o.readScopes, scopes...) }
}

// WithFixedNames fixes the entry names of scope, a writable scope: a
// memory_save of any other name in it is refused, and so is a
// memory_forget of one of these, each with an error naming the fixed
// entries, which the writers' descriptions state too. memory_patch edits
// them as any entry. It is for a scope of a few named blocks the model
// rewrites and never adds to or removes, Letta's persona and human: a
// model told to rewrite one otherwise saves a new name beside it. The
// last call for a scope holds.
//
// The scope must be one passed to [Tools], and the names kebab-case,
// at least one and each given once; [Tools] panics otherwise.
func WithFixedNames(scope Scope, names ...string) ToolOption {
	return func(o *toolOptions) {
		if o.fixed == nil {
			o.fixed = map[Scope][]string{}
		}
		o.fixed[scope] = slices.Clone(names)
	}
}

// WithInsert adds memory_insert, which adds a passage to one of scopes
// without the model naming it: the tool names the entry, see
// [InsertName], creates it under the must-not-exist precondition, so an
// insert never overwrites, and says the name in its result. It is
// Letta's archival insert: a fact that belongs to no entry the model
// would name, found again with memory_search.
//
// Each scope must be one passed to [Tools], given once, and not one
// whose names [WithFixedNames] fixed; [Tools] panics otherwise.
func WithInsert(scopes ...Scope) ToolOption {
	return func(o *toolOptions) { o.insert = append(o.insert, scopes...) }
}

// WithArchive says which of the writable scopes are archives: scopes the
// block does not show, so the model does not know what an entry of one
// holds, or that there is one. memory_save, which replaces an entry whole,
// does not write them, and says so; a set over archives alone has no
// memory_save. memory_patch, whose edit is anchored in text the model read,
// and memory_forget do, and a product offers memory_insert for them, which
// overwrites nothing ([WithInsert]).
//
// Each scope must be one passed to [Tools], given once, and not one whose
// names [WithFixedNames] fixed; [Tools] panics otherwise.
func WithArchive(scopes ...Scope) ToolOption {
	return func(o *toolOptions) { o.archive = append(o.archive, scopes...) }
}

// WithSearchReads sets the labels memory_search's output carries, its
// [agenttool.Flow] Reads, which a harness writes as the trust of the
// result in the session and a policy decides on: untrusted unless the
// product says otherwise, since memory a model wrote may carry an
// instruction it read elsewhere, and the result is that text. With no
// labels the output is declared to hold neither untrusted nor private
// content, which a product says only of scopes people alone write; it
// passes the union of the labels it gives the scopes to [WithScopeTrust].
func WithSearchReads(labels ...agenttool.Label) ToolOption {
	return func(o *toolOptions) {
		o.searchReads = slices.Clone(labels)
		o.searchReadsSet = true
	}
}

// WithIndexScopes tells the tools which scopes the product renders as
// an index, with [WithScopeIndex]: the block shows those entries by
// their heading line alone, so the model needs memory_read to read one
// by name, and [Tools] offers it, as RFC 0001 §6.11 requires. Each scope
// must be one passed to [Tools] or to [WithReadScopes], given once;
// [Tools] panics otherwise. Pass the same options to [Usage].
func WithIndexScopes(scopes ...Scope) ToolOption {
	return func(o *toolOptions) { o.indexScopes = append(o.indexScopes, scopes...) }
}

// WithIndexScopesOf is [WithIndexScopes] of the scopes the render
// options opts render as an index, [WithScopeIndex]: a product passes
// it the options it passes [Render], so the tools offer memory_read
// exactly when the block names it, and passes the same tool options to
// [Usage]. A block that renders a scope as an index names memory_read in
// its index note and its omission lines, since RFC 0001 §6.11 requires
// a product that renders an index to offer it; deriving the tool
// options from the render's keeps the two from drifting apart.
//
// Every scope the render options index must be one passed to [Tools]
// or to [WithReadScopes]; [Tools] panics otherwise, naming this option,
// as it panics on every misconfiguration. Such an index would send the
// model to memory_read for entries memory_read cannot read (RFC 0001
// §6.11), so it is refused when the tools are built rather than
// ignored, as [Render] ignores it.
func WithIndexScopesOf(opts ...RenderOption) ToolOption {
	var ro renderOptions
	for _, opt := range opts {
		opt(&ro)
	}
	scopes := make([]Scope, 0, len(ro.index))
	for s := range ro.index {
		scopes = append(scopes, s)
	}
	slices.Sort(scopes)
	return func(o *toolOptions) {
		o.indexScopes = append(o.indexScopes, scopes...)
		o.indexOf = append(o.indexOf, scopes...)
	}
}

// WithRead offers memory_read whether or not a scope renders as an
// index: a host that leaves the block out, and so the entries it would
// have shown, gives the model a read by name beside memory_search.
// Pass the same options to [Usage].
func WithRead() ToolOption {
	return func(o *toolOptions) { o.read = true }
}

// offersRead reports whether a tool set built with o offers memory_read.
func (o toolOptions) offersRead() bool { return o.read || len(o.indexScopes) > 0 }

// withClock sets the clock memory_insert names entries by, for tests.
func withClock(now func() time.Time) ToolOption {
	return func(o *toolOptions) { o.now = now }
}

// insertAttempts bounds the suffixes memory_insert tries for one name.
const insertAttempts = 100

// InsertName is the name memory_insert gives the n-th entry it tries
// for content written at time at: the UTC date and time to the second,
// "YYYYMMDD-HHMMSS", a hyphen and the first eight hexadecimal digits of
// the content's hash, and, for n of 2 or more, a hyphen and n. Names
// sort by time, and the block renders in name order, so under the
// budget the oldest inserts are shown first and the newest are left
// out. A second insert of one content in one second takes "-2".
func InsertName(at time.Time, content string, n int) string {
	name := at.UTC().Format("20060102-150405") + "-" + strings.TrimPrefix(Hash(content), "sha256:")[:8]
	if n >= 2 {
		name += "-" + strconv.Itoa(n)
	}
	return name
}

type saveArgs struct {
	Scope   string            `json:"scope,omitempty" desc:"Which memory the entry belongs to"`
	Name    string            `json:"name" desc:"Kebab-case name, unique within the scope: lowercase letters, digits and hyphens"`
	Content string            `json:"content" desc:"The whole content of the entry, Markdown"`
	Meta    map[string]string `json:"meta,omitempty" desc:"Metadata beside the content: a description is shown in the block and the index; keys are kebab-case, values one line. Omit it to keep the metadata the entry has; give {} to clear it"`
}

type patchArgs struct {
	Scope   string `json:"scope,omitempty" desc:"Which memory the entry belongs to"`
	Name    string `json:"name" desc:"The entry to edit"`
	OldText string `json:"old_text" desc:"Text that appears exactly once in the entry, copied exactly"`
	NewText string `json:"new_text" desc:"What replaces it; empty removes it"`
}

type insertArgs struct {
	Scope   string            `json:"scope,omitempty" desc:"Which memory the passage belongs to"`
	Content string            `json:"content" desc:"The passage to keep, Markdown"`
	Meta    map[string]string `json:"meta,omitempty" desc:"Metadata beside the content: a description is shown in the block and the index; keys are kebab-case, values one line"`
}

type forgetArgs struct {
	Scope string `json:"scope,omitempty" desc:"Which memory the entry belongs to"`
	Name  string `json:"name" desc:"The entry to remove"`
}

type readArgs struct {
	Scope string `json:"scope,omitempty" desc:"Which memory the entry belongs to"`
	Name  string `json:"name" desc:"The entry to read"`
}

type searchArgs struct {
	Query         string            `json:"query" desc:"Words that must all appear in an entry's name, metadata or content, in any case"`
	Scopes        []string          `json:"scopes,omitempty" desc:"Which memories to search; all of them when omitted"`
	Limit         int               `json:"limit,omitempty" desc:"At most this many entries; keep it low, results stay in the conversation"`
	Any           bool              `json:"any,omitempty" desc:"Match entries holding any of the words rather than all of them, best matches first"`
	Meta          map[string]string `json:"meta,omitempty" desc:"Only entries whose metadata has each of these keys with exactly this value"`
	UpdatedAfter  string            `json:"updated_after,omitempty" desc:"Only entries last written after this time, RFC 3339"`
	UpdatedBefore string            `json:"updated_before,omitempty" desc:"Only entries last written before this time, RFC 3339"`
}

// searchOptionArgs are memory_search's arguments that are search
// options, by option name: each is in the schema only when the store
// supports it.
var searchOptionArgs = []string{SearchAny, SearchMeta, SearchUpdatedAfter, SearchUpdatedBefore}

// Tools returns the tools through which the model reaches store,
// restricted to the scopes the product allows: memory_save,
// memory_patch, memory_forget and memory_search; memory_read after them
// when [WithIndexScopes] names a scope or [WithRead] is given; and
// memory_insert last when [WithInsert] names a scope. memory_read reads
// one entry whole by scope and name, from the writable and the read
// scopes, for an entry the block shows as an index entry
// ([WithScopeIndex]) or left out; it is read-only, safe to replay and
// reads what memory_search reads. A call that names a
// scope outside the list is an error the model sees, and the list is
// in the schema as an enum, not only in the description; a call that
// omits the scope is an error too, unless the product allows one scope
// and there is nothing to choose. Every write is a function call in
// the transcript, and the store's journal records it under the
// session on the context, see [WithSession]. A write's result carries
// that journal record as [WriteRecord] in its Details, which a
// recorder writes beside the call under [WriteNS] and the model never
// sees. Tools panics with no scopes, since a tool set that can reach
// nothing is a programming error.
//
// memory_search is annotated read-only, memory_save and memory_forget
// destructive, since a save replaces the entry whole, and memory_patch
// neither; none is open-world. See [agenttool.Annotations].
//
// memory_search claims [agenttool.ReplaySafe], so a harness resuming a
// session runs again a search a crash cut off. The writers claim
// nothing and read as [agenttool.ReplayUnknown]: none of them is safe
// to run twice as it stands. A save run again is recorded as a second
// write and, under [WithRendered], based on the block rather than on
// its own first run, so [LostUpdates] reports the session's own write
// as lost; a patch run again fails because old_text is gone, or edits
// twice when new_text contains it; a forget run again removes whatever
// another session saved under the name in between.
//
// [WithReadScopes] adds scopes memory_search reaches and the writers
// refuse, [WithRendered] anchors memory_save to the block the model
// read, [WithFixedNames] fixes a scope's entry names, and [WithInsert]
// adds memory_insert.
//
// The tools are safe for concurrent use, and one tool set may serve
// several sessions at once: each call's session is [SessionFrom] its
// context, journaled on its writes, and under [WithRendered] the record
// of a session's own writes is kept per session, for the 1024 sessions
// that wrote most recently, so a tool set serving a session per caller
// stays bounded however many callers it serves. What a caller shares
// by sharing a tool set is what its options say: the store, the
// scopes, and the one manifest function of [WithRendered], which must
// then return the manifest of the block the calling session reads,
// from the context's session if the sessions' blocks differ. A product
// that cannot tell its sessions' manifests apart in that function
// gives each session its own tool set. Calls without a session share
// nothing but the manifest.
//
// The schema check is the tools' own, added with [agenttool.Wrap]; a
// host that unwraps a tool and executes what is inside skips it, and
// the single read of [WithRendered] before the store with it.
func Tools(store Store, scopes []Scope, opts ...ToolOption) []agenttool.Tool {
	if len(scopes) == 0 {
		panic("agentmemory.Tools: no scopes")
	}
	for i, s := range scopes {
		if !ValidScope(s) {
			panic(fmt.Sprintf("agentmemory.Tools: scope %q is not kebab-case", s))
		}
		if slices.Contains(scopes[:i], s) {
			panic(fmt.Sprintf("agentmemory.Tools: scope %q is given twice", s))
		}
	}
	o := toolOptions{searchLimit: DefaultSearchLimit, searchBytes: DefaultSearchBytes}
	for _, opt := range opts {
		opt(&o)
	}
	for i, s := range o.readScopes {
		if !ValidScope(s) {
			panic(fmt.Sprintf("agentmemory.Tools: read scope %q is not kebab-case", s))
		}
		if slices.Contains(o.readScopes[:i], s) {
			panic(fmt.Sprintf("agentmemory.Tools: read scope %q is given twice", s))
		}
		if slices.Contains(scopes, s) {
			panic(fmt.Sprintf("agentmemory.Tools: scope %q is both writable and read-only", s))
		}
	}
	for scope, names := range o.fixed {
		if !slices.Contains(scopes, scope) {
			panic(fmt.Sprintf("agentmemory.Tools: fixed names for %q, which is not a writable scope", scope))
		}
		if len(names) == 0 {
			panic(fmt.Sprintf("agentmemory.Tools: no fixed names for %q", scope))
		}
		for i, n := range names {
			if !ValidName(n) {
				panic(fmt.Sprintf("agentmemory.Tools: fixed name %q is not kebab-case", n))
			}
			if slices.Contains(names[:i], n) {
				panic(fmt.Sprintf("agentmemory.Tools: fixed name %q is given twice", n))
			}
		}
	}
	for i, s := range o.insert {
		if !slices.Contains(scopes, s) {
			panic(fmt.Sprintf("agentmemory.Tools: insert into %q, which is not a writable scope", s))
		}
		if slices.Contains(o.insert[:i], s) {
			panic(fmt.Sprintf("agentmemory.Tools: insert scope %q is given twice", s))
		}
		if o.fixed[s] != nil {
			panic(fmt.Sprintf("agentmemory.Tools: insert into %q, whose names are fixed", s))
		}
	}
	for i, s := range o.archive {
		if !slices.Contains(scopes, s) {
			panic(fmt.Sprintf("agentmemory.Tools: archive %q, which is not a writable scope", s))
		}
		if slices.Contains(o.archive[:i], s) {
			panic(fmt.Sprintf("agentmemory.Tools: archive %q is given twice", s))
		}
		if o.fixed[s] != nil {
			panic(fmt.Sprintf("agentmemory.Tools: archive %q, whose names are fixed", s))
		}
	}
	for i, s := range o.indexScopes {
		if !ValidScope(s) {
			panic(fmt.Sprintf("agentmemory.Tools: index scope %q is not kebab-case", s))
		}
		if slices.Contains(o.indexScopes[:i], s) {
			panic(fmt.Sprintf("agentmemory.Tools: index scope %q is given twice", s))
		}
		if !slices.Contains(scopes, s) && !slices.Contains(o.readScopes, s) {
			if slices.Contains(o.indexOf, s) {
				panic(fmt.Sprintf("agentmemory.Tools: WithIndexScopesOf: the render options index scope %q, which is neither a writable nor a read scope, so memory_read could not read its entries; pass the scope to Tools or WithReadScopes, or render it whole", s))
			}
			panic(fmt.Sprintf("agentmemory.Tools: index scope %q is neither a writable nor a read scope", s))
		}
	}
	if o.now == nil {
		o.now = time.Now
	}
	if o.searchLimit <= 0 {
		o.searchLimit = DefaultSearchLimit
	}
	if o.searchBytes <= 0 {
		o.searchBytes = DefaultSearchBytes
	}
	t := &toolset{store: store, scopes: scopes, opts: o}
	t.saves = slices.DeleteFunc(slices.Clone(scopes), t.archived)
	searchable := slices.Concat(scopes, o.readScopes)
	// Every tool carries a title, so none of them has the zero
	// annotations, which a host such as mcpserver reads as none at all
	// and MCP then defaults to destructive and open-world.
	var out []agenttool.Tool
	if len(t.saves) > 0 {
		out = append(out, tool(SaveTool, t.saveDescription(), t.save, t.saves, t.refuseSave, t.read, agenttool.Annotations{Title: "Save memory entry", Destructive: true}, agenttool.ReplayUnknown, nil))
	}
	out = append(out,
		tool(PatchTool, t.patchDescription(), t.patch, scopes, t.refuseWrite, t.read, agenttool.Annotations{Title: "Edit memory entry"}, agenttool.ReplayUnknown, nil),
		tool(ForgetTool, t.forgetDescription(), t.forget, scopes, t.refuseWrite, t.read, agenttool.Annotations{Title: "Forget memory entry", Destructive: true}, agenttool.ReplayUnknown, nil),
		tool(SearchTool, t.searchDescription(), t.search, searchable, nil, nil, agenttool.Annotations{Title: "Search memory", ReadOnly: true}, agenttool.ReplaySafe, &agenttool.Flow{Reads: t.searchReads()}, t.unsupported()...),
	)
	if o.offersRead() {
		// memory_read returns what memory_search does, one entry by
		// name, so it reads what the search reads.
		out = append(out, tool(ReadTool, t.readDescription(), t.readEntry, searchable, nil, nil, agenttool.Annotations{Title: "Read memory entry", ReadOnly: true}, agenttool.ReplaySafe, &agenttool.Flow{Reads: t.searchReads()}))
	}
	if len(o.insert) > 0 {
		// An insert never overwrites, so it is not destructive; run
		// again it inserts again, so it is neither idempotent nor safe
		// to replay.
		out = append(out, tool(InsertTool, t.insertDescription(), t.insertEntry, o.insert, t.refuseWrite, t.read, agenttool.Annotations{Title: "Insert memory entry"}, agenttool.ReplayUnknown, nil))
	}
	return out
}

// tool builds one memory tool over a schema that names the scopes, and
// checks a call against that schema before it runs.
//
// The check is the tool's own. agenttool validates against the schema
// it reflected, and skips it for a schema given through WithParameters,
// since it cannot know what that schema promises; these tools build
// their own schema to name the scopes, so they check it themselves.
// Without it every required property and every enum is advice: a
// memory_patch that omits new_text would decode to the empty string and
// delete old_text rather than come back as an error the model can read.
// The check is added with [agenttool.Wrap], which forwards every
// property the tool declares, its annotations among them.
//
// A writer's schema leaves the scopes it does not write out of its enum,
// so a call naming one would fail the schema with a list of the others;
// refuseScope, a writer's, is asked first, so the model is told that the
// scope is read-only, or an archive, as the description says.
//
// refuse, a writer's, is checked before both: a write in a turn whose
// block was left out is refused whatever its arguments, since the
// model composed it from nothing it was shown. It returns the context
// the call runs under, which carries what it read.
//
// replay is the tool's claim for every call, forwarded through the
// wrapper as its annotations are.
func tool[Args, Out any](name, description string, fn func(context.Context, Args) (Out, error), scopes []Scope, refuseScope func(Scope) error, refuse func(context.Context) (context.Context, error), a agenttool.Annotations, replay agenttool.Replay, flow *agenttool.Flow, drop ...string) agenttool.Tool {
	tree, schema := scopeSchema[Args](scopes, drop...)
	opts := []agenttool.Option{agenttool.WithParameters(schema), agenttool.WithAnnotations(a)}
	if flow != nil {
		opts = append(opts, agenttool.WithFlow(*flow))
	}
	if replay != agenttool.ReplayUnknown {
		opts = append(opts, agenttool.WithReplay(func(context.Context, json.RawMessage) agenttool.Replay { return replay }))
	}
	inner := agenttool.New(name, description, fn, opts...)
	return agenttool.Wrap(inner, func(ctx context.Context, call agenttool.Call) (agenttool.Result, error) {
		if refuse != nil {
			var err error
			if ctx, err = refuse(ctx); err != nil {
				return agenttool.Result{}, err
			}
		}
		if refuseScope != nil {
			if err := refuseScope(scopeArg(call.Args)); err != nil {
				return agenttool.Result{}, err
			}
		}
		if err := tree.ValidateJSON(call.Args); err != nil {
			return agenttool.Result{}, err
		}
		return inner.Execute(ctx, call)
	})
}

// scopeArg is the scope args name, "" for none, including for arguments
// the schema check will refuse on their own.
func scopeArg(args json.RawMessage) Scope {
	var a struct {
		Scope Scope `json:"scope"`
	}
	if json.Unmarshal(args, &a) != nil {
		return ""
	}
	return a.Scope
}

// refuseWrite refuses a scope no writer writes.
func (t *toolset) refuseWrite(s Scope) error {
	if slices.Contains(t.opts.readScopes, s) {
		return readOnlyError(s)
	}
	return nil
}

// refuseSave refuses a scope memory_save does not write.
func (t *toolset) refuseSave(s Scope) error {
	if t.archived(s) {
		return archiveError(s)
	}
	return t.refuseWrite(s)
}

func (t *toolset) archived(s Scope) bool { return slices.Contains(t.opts.archive, s) }

func readOnlyError(s Scope) error { return fmt.Errorf("scope %s is read-only", s) }

func archiveError(s Scope) error {
	return fmt.Errorf("scope %s is an archive, which memory_save does not write: it would replace an entry you were not shown; change one with memory_patch", s)
}

// scopeSchema reflects an argument type and writes the scopes a
// product allows into the schema: an enum on scope, and on the items of
// scopes, so the model is steered by what it is sent rather than by
// prose it may not follow, and scope required when there is more than
// one, so a call that omits it is an error it can read rather than a
// write into whichever scope happens to be first. The schema is built
// here because the allowed scopes are chosen at this call and a struct
// tag cannot carry them.
//
// It returns the tree as well as the JSON, because a schema given
// through WithParameters is not one agenttool validates against: the
// tools check it themselves, see [checked]. The call-time check in
// scope stays too, for a caller that reaches a tool function another
// way.
func scopeSchema[Args any](scopes []Scope, drop ...string) (*agenttool.Schema, json.RawMessage) {
	var zero Args
	tree, err := agenttool.Reflect(reflect.TypeOf(&zero).Elem())
	if err != nil {
		panic(fmt.Sprintf("agentmemory.Tools: %v", err))
	}
	tree.Properties = slices.DeleteFunc(tree.Properties, func(p agenttool.Property) bool { return slices.Contains(drop, p.Name) })
	tree.Required = slices.DeleteFunc(tree.Required, func(n string) bool { return slices.Contains(drop, n) })
	values := make([]any, 0, len(scopes))
	for _, s := range scopes {
		values = append(values, string(s))
	}
	for _, p := range tree.Properties {
		switch p.Name {
		case "scope":
			p.Schema.Enum = values
			if len(scopes) > 1 {
				p.Schema.Description = "Which memory the entry belongs to; name one of the values"
				tree.Required = append([]string{"scope"}, tree.Required...)
			}
		case "scopes":
			if p.Schema.Items != nil {
				p.Schema.Items.Enum = values
			}
		}
	}
	data, err := json.Marshal(tree)
	if err != nil {
		panic(fmt.Sprintf("agentmemory.Tools: %v", err))
	}
	return tree, data
}

type toolset struct {
	store  Store
	scopes []Scope
	// saves are the scopes memory_save writes: all but the archives.
	saves []Scope
	opts  toolOptions

	// own is what each session's own writes left each entry as, since
	// the block in force for it was rendered; see [toolset.noteWrite].
	own ownWrites
}

// ownWrites is, per session, the state each entry the session wrote
// through the tool set was left in, under the manifest it was written
// against. What the block showed a session follows that session's own
// writes until its block is rendered again: the model knows what it
// wrote, so a save then a forget of one entry in one turn is not
// refused as a change made after the render, nor a second save reported
// as lost. Another session's write is never taken for what a session
// was shown, so one tool set serves several sessions. A manifest whose
// hash moved is a new render, and starts clean. A call without a
// session on its context, [SessionFrom] empty, records and reads
// nothing here: it is held to the block's hashes alone.
//
// It holds the [ownSessionsMax] sessions that wrote most recently. A
// session's record is otherwise dropped only when that session calls
// again under another render, so a tool set serving a caller per
// session, as an A2A server running every caller on one tool set does,
// would keep one per finished caller for the life of the process. A
// dropped session is checked as a call without a session is: held to
// the block's hashes for an entry the block showed, the safe side, and
// to the stored entry for one it did not, which loses the check of an
// entry the session created since the render; see [WithRendered].
type ownWrites struct {
	mu       sync.Mutex
	sessions map[string]*sessionWrites
	// writes numbers the writes recorded, so the session that wrote
	// least recently is the one with the lowest last.
	writes uint64
}

// ownSessionsMax is the most sessions [ownWrites] keeps a record for.
const ownSessionsMax = 1024

// sessionWrites is one session's own writes under one render of its
// block: the render's number, or, for a manifest without one, its hash.
type sessionWrites struct {
	render   uint64
	manifest string
	entries  map[ownKey]ownState
	last     uint64
}

// under reports whether sw was recorded under the render m is: the same
// render, or, for a manifest with no render number, one of the same
// hash h.
func (sw *sessionWrites) under(m Manifest, h string) bool {
	if m.render != 0 || sw.render != 0 {
		return sw.render == m.render
	}
	return sw.manifest == h
}

type ownKey struct {
	scope Scope
	name  string
}

type ownState struct {
	hash string
	gone bool
}

// noteWrite records what a write of the tool set's own left the entry
// as, under the manifest the call read; see [ownWrites].
func (t *toolset) noteWrite(ctx context.Context, c *Change) {
	session := SessionFrom(ctx)
	m, ok := t.rendered(ctx)
	if !ok || c == nil || session == "" {
		return
	}
	h := m.Hash()
	t.own.mu.Lock()
	defer t.own.mu.Unlock()
	if t.own.sessions == nil {
		t.own.sessions = map[string]*sessionWrites{}
	}
	sw := t.own.sessions[session]
	if sw == nil {
		t.own.evict()
	}
	if sw == nil || !sw.under(m, h) {
		sw = &sessionWrites{render: m.render, manifest: h, entries: map[ownKey]ownState{}}
		t.own.sessions[session] = sw
	}
	t.own.writes++
	sw.last = t.own.writes
	sw.entries[ownKey{c.Entry.Scope, c.Entry.Name}] = ownState{hash: c.Entry.Hash, gone: c.Entry.Deleted}
}

// evict drops the session that wrote least recently when the record is
// full, to make room for another. The caller holds mu.
func (o *ownWrites) evict() {
	if len(o.sessions) < ownSessionsMax {
		return
	}
	var oldest string
	var at uint64
	for s, sw := range o.sessions {
		if oldest == "" || sw.last < at {
			oldest, at = s, sw.last
		}
	}
	delete(o.sessions, oldest)
}

// ownWrite returns what the session's own write left the entry as under
// the render m, of hash h, and whether it wrote it since that render. A
// session's record made under another render is dropped: the record
// lives until the session's next render, so a later render that comes
// back to an earlier hash does not revive it.
func (t *toolset) ownWrite(session string, m Manifest, h string, scope Scope, name string) (ownState, bool) {
	if session == "" {
		return ownState{}, false
	}
	t.own.mu.Lock()
	defer t.own.mu.Unlock()
	sw := t.own.sessions[session]
	if sw == nil {
		return ownState{}, false
	}
	if !sw.under(m, h) {
		delete(t.own.sessions, session)
		return ownState{}, false
	}
	st, ok := sw.entries[ownKey{scope, name}]
	return st, ok
}

// reader is the tool that reads an entry by name: memory_read when the
// tool set offers it, and memory_search, which may find it, otherwise.
func (t *toolset) reader() string {
	if t.opts.offersRead() {
		return ReadTool
	}
	return SearchTool
}

// scopeList names the choices for a tool description. With one scope
// the argument may be left out, since there is nothing to choose; with
// more than one it is required, so the failure mode of forgetting it
// is an error rather than a fact written into whichever scope the
// product listed first.
func scopeList(scopes []Scope) string {
	if len(scopes) == 1 {
		return fmt.Sprintf("Scope: %s, the only one; the argument may be left out.", scopes[0])
	}
	return fmt.Sprintf("Scopes: %s; name one on every call.", strings.Join(names(scopes), ", "))
}

func names(scopes []Scope) []string {
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		out = append(out, string(s))
	}
	return out
}

// writerScopes is the scope sentence of a writer's description: the
// scopes it writes, and the ones it refuses with the message it gives.
func (t *toolset) writerScopes(scopes []Scope) string {
	list := scopeList(scopes)
	for _, s := range t.scopes {
		if names := t.opts.fixed[s]; names != nil {
			list += fmt.Sprintf(" Scope %s holds the fixed entries %s: memory_save writes only those names there, and memory_forget does not remove them.", s, strings.Join(names, ", "))
		}
	}
	for _, s := range t.opts.readScopes {
		list += fmt.Sprintf(" Scope %s is read-only: memory_search reads it, and a write to it is refused with %q.", s, readOnlyError(s).Error())
	}
	return list
}

// fixedSave refuses a save of a name the scope does not fix.
func (t *toolset) fixedSave(scope Scope, name string) error {
	names := t.opts.fixed[scope]
	if names == nil || slices.Contains(names, name) {
		return nil
	}
	return fmt.Errorf("scope %s holds the fixed entries %s, and memory_save writes only those; %s is not one of them, so rewrite the one it belongs in", scope, strings.Join(names, ", "), name)
}

// fixedForget refuses a forget of a fixed name.
func (t *toolset) fixedForget(scope Scope, name string) error {
	names := t.opts.fixed[scope]
	if !slices.Contains(names, name) {
		return nil
	}
	return fmt.Errorf("%s/%s is one of the fixed entries of scope %s, %s, and is not forgotten; rewrite it with memory_save or edit it with memory_patch", scope, name, scope, strings.Join(names, ", "))
}

// searchScopes is the scope sentence of memory_search's description:
// every scope it reaches, which are all searched when a call names
// none.
func (t *toolset) searchScopes() string {
	all := slices.Concat(t.scopes, t.opts.readScopes)
	if len(all) == 1 {
		return fmt.Sprintf("Scope: %s, the only one; scopes may be left out.", all[0])
	}
	list := fmt.Sprintf("Scopes: %s; all of them when scopes is left out.", strings.Join(names(all), ", "))
	if len(t.opts.readScopes) > 0 {
		list += fmt.Sprintf(" Read-only, so for reading: %s.", strings.Join(names(t.opts.readScopes), ", "))
	}
	return list
}

func (t *toolset) saveDescription() string {
	scopes := t.writerScopes(t.saves)
	for _, s := range t.opts.archive {
		scopes += fmt.Sprintf(" Scope %s is an archive, whose entries you are not shown, and is not written with memory_save.", s)
	}
	return fmt.Sprintf("Create a memory entry, or replace one whole. To edit an existing entry prefer memory_patch, which sends only the change. Content is Markdown of at most %d bytes; a larger write is refused with the sizes. Give a description in meta so the entry can be found. meta replaces the entry's metadata when you give it and keeps what is there when you leave it out, so send an empty object to clear it. The result says what the write replaced and what became of the metadata. %s",
		t.store.MaxEntryBytes(), scopes)
}

func (t *toolset) patchDescription() string {
	return "Edit a memory entry by replacing old_text with new_text. old_text must appear exactly once in the entry, copied exactly; the call fails and says so when it is absent or repeated. The memory block shows headings of levels one to three at level four and escapes a line that starts with <, so copy such text from " + t.reader() + ", which shows the entry as stored. Prefer this to memory_save for an edit: the call is the size of the change, and the edit is anchored in the stored text, so a change another session made in the meantime is kept. " + t.writerScopes(t.scopes)
}

func (t *toolset) forgetDescription() string {
	note := ""
	if t.opts.rendered != nil {
		note = "An entry the memory block shows is removed only while it holds what the block shows; when it changed since, the call fails and says so. "
	}
	return "Remove a memory entry. The store's journal keeps its last content. " + note + t.writerScopes(t.scopes)
}

func (t *toolset) readDescription() string {
	return fmt.Sprintf("Read one memory entry whole by its scope and name: its content as stored, its size and its hash. Use it for an entry the memory block lists without its content, as an index does, or one it left out over the budget. An entry over %d bytes is refused with its size. %s",
		t.opts.searchBytes, t.readScopeList())
}

// readScopeList names memory_read's choices: the writable scopes and
// the read scopes, of which a call names one, or, with one in all,
// may leave it out.
func (t *toolset) readScopeList() string {
	all := names(slices.Concat(t.scopes, t.opts.readScopes))
	if len(all) == 1 {
		return fmt.Sprintf("Scope: %s, the only one; the argument may be left out.", all[0])
	}
	return fmt.Sprintf("Scopes: %s; name one on every call.", strings.Join(all, ", "))
}

func (t *toolset) insertDescription() string {
	list := fmt.Sprintf("Scopes: %s; name one on every call.", strings.Join(names(t.opts.insert), ", "))
	if len(t.opts.insert) == 1 {
		list = fmt.Sprintf("Scope: %s, the only one; the argument may be left out.", t.opts.insert[0])
	}
	return fmt.Sprintf("Add a passage to memory without naming it: the entry is named for the time and the content, never overwrites another, and the result says its name. Use it for a fact that belongs in no entry you would name; find it again with memory_search. Content is Markdown of at most %d bytes. %s",
		t.store.MaxEntryBytes(), list)
}

func (t *toolset) searchDescription() string {
	return fmt.Sprintf("Find memory entries: the ones the memory block omits, or one to read whole before editing it. Every word of the query must appear in an entry's name, one of its metadata values, such as its description, or its content, in any case.%s Returns up to %d entries unless limit says otherwise, and at most %d bytes of content; the rest are listed by name. Results stay in the conversation, so search for what you need and no more. %s",
		t.optionsSentence(), t.opts.searchLimit, t.opts.searchBytes, t.searchScopes())
}

// searchReads is memory_search's Reads: [WithSearchReads]'s labels, or
// untrusted.
func (t *toolset) searchReads() []agenttool.Label {
	if t.opts.searchReadsSet {
		return t.opts.searchReads
	}
	return []agenttool.Label{agenttool.LabelUntrusted}
}

// unsupported returns the search options the store does not support,
// which memory_search leaves out of its schema.
func (t *toolset) unsupported() []string {
	have := SearchSupport(t.store)
	return slices.DeleteFunc(slices.Clone(searchOptionArgs), func(n string) bool { return slices.Contains(have, n) })
}

// optionsSentence says which options memory_search offers.
func (t *toolset) optionsSentence() string {
	have := SearchSupport(t.store)
	var parts []string
	if slices.Contains(have, SearchAny) {
		parts = append(parts, "any matches an entry holding any of the words, best first")
	}
	if slices.Contains(have, SearchMeta) {
		parts = append(parts, "meta keeps entries whose metadata has those values")
	}
	if slices.Contains(have, SearchUpdatedAfter) || slices.Contains(have, SearchUpdatedBefore) {
		var b []string
		for _, n := range []string{SearchUpdatedAfter, SearchUpdatedBefore} {
			if slices.Contains(have, n) {
				b = append(b, n)
			}
		}
		parts = append(parts, strings.Join(b, " and ")+" bound when an entry was last written")
	}
	if len(parts) == 0 {
		return ""
	}
	return " Options: " + strings.Join(parts, "; ") + "."
}

// scope resolves a call's scope argument to an allowed scope. An
// omitted scope is the only scope when there is one, and an error
// naming the choices when there are several.
func (t *toolset) scope(s string) (Scope, error) { return oneOf(t.scopes, s, t.refuseWrite) }

func oneOf(scopes []Scope, s string, refuse func(Scope) error) (Scope, error) {
	if s == "" {
		if len(scopes) == 1 {
			return scopes[0], nil
		}
		return "", fmt.Errorf("scope is required; name one of: %s", strings.Join(names(scopes), ", "))
	}
	if slices.Contains(scopes, Scope(s)) {
		return Scope(s), nil
	}
	if err := refuse(Scope(s)); err != nil {
		return "", err
	}
	return "", fmt.Errorf("scope %q is not available; %s", s, scopeList(scopes))
}

// readScope resolves one of a search's scopes, which may be a read
// scope as well as a writable one.
func (t *toolset) readScope(s string) (Scope, error) {
	all := slices.Concat(t.scopes, t.opts.readScopes)
	if slices.Contains(all, Scope(s)) {
		return Scope(s), nil
	}
	return "", fmt.Errorf("scope %q is not available; %s", s, t.searchScopes())
}

// wrote builds a write's result: the line the model reads, and the
// journal record beside it as details only a recorder sees.
func wrote(tool string, c *Change, format string, args ...any) (agenttool.Result, error) {
	res := agenttool.Text(fmt.Sprintf(format, args...))
	if c != nil {
		res.Details = WriteRecord{Tool: tool, Change: *c}
	}
	return res, nil
}

// save writes the whole entry. It reads the stored one first for two
// reasons: a call that leaves meta out means the content, not the
// description, so the stored metadata is carried forward rather than
// deleted in silence; and the write then names the state it was built
// on, so the journal can show a write that lost another's. Put stays a
// replace of the whole entry, because a store whose write is sometimes
// a merge cannot keep the journal a list of full states.
//
// The state it was built on is the one the model composed from when
// the product says what that was, see [WithRendered]: the model wrote
// content from the block, not from this read, and a write that landed
// between the two is the one this save discards.
func (t *toolset) save(ctx context.Context, a saveArgs) (agenttool.Result, error) {
	scope, err := oneOf(t.saves, a.Scope, t.refuseSave)
	if err != nil {
		return agenttool.Result{}, err
	}
	if err := t.fixedSave(scope, a.Name); err != nil {
		return agenttool.Result{}, err
	}
	stored, err := t.store.Get(ctx, scope, a.Name)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return agenttool.Result{}, err
	}
	if errors.Is(err, ErrNotFound) {
		stored = nil
	}
	shown, fromBlock := t.shown(ctx, scope, a.Name, false)
	var base []PutOption
	switch {
	case fromBlock:
		base = append(base, BasedOn(shown))
	case stored != nil:
		base = append(base, BasedOn(stored.Hash))
	default:
		// Built on no entry: a create another session made in between
		// is then a fork the journal shows, not an overwrite it hides.
		base = append(base, BasedOn(""))
	}
	if stored == nil {
		// And on no metadata, so a concurrent create with metadata is
		// refused rather than written over.
		base = append(base, IfMetaHash(""))
	}
	// A save that leaves meta out keeps the metadata it read, so it is
	// conditional on it, and reads the metadata again when another
	// session changed it in between; the base stays the first read's,
	// so a content change in between is still the fork the journal
	// shows.
	var e Entry
	var c *Change
	for attempt := 1; ; attempt++ {
		e = Entry{Scope: scope, Name: a.Name, Content: a.Content, Meta: a.Meta}
		opts := base
		if stored != nil && a.Meta == nil {
			e.Meta = stored.Meta
			opts = append(slices.Clone(base), IfMetaHash(MetaHash(stored.Meta)))
		}
		c, err = t.store.Put(ctx, e, opts...)
		var ce *ConflictError
		kept := stored != nil && a.Meta == nil
		if err == nil || !kept || !errors.As(err, &ce) || !ce.Meta || attempt == patchAttempts {
			break
		}
		if stored, err = t.store.Get(ctx, scope, a.Name); errors.Is(err, ErrNotFound) {
			stored = nil
		} else if err != nil {
			return agenttool.Result{}, err
		}
	}
	if err != nil {
		return agenttool.Result{}, err
	}
	t.noteWrite(ctx, c)
	return wrote(SaveTool, c, "Saved %s/%s (%d of %d bytes) %s — %s; %s%s",
		scope, a.Name, len(a.Content), t.store.MaxEntryBytes(), Hash(a.Content), savedWhat(stored), metaWhat(stored, a.Meta, e.Meta), t.basedWhat(stored, shown, fromBlock))
}

// renderedKey is the context key of the manifest a writer's call read,
// once, from [WithRendered].
type renderedKey struct{}

// read returns ctx carrying the manifest of the block the model is
// reading, read once for the call from [WithRendered], and refuses the
// write with [ErrBlockDropped] when that manifest records a block left
// out whole. The save that runs under ctx takes its base from the same
// read, so a manifest that moves during the call cannot pass the
// refusal and then base the save on a block the model was not shown.
func (t *toolset) read(ctx context.Context) (context.Context, error) {
	if t.opts.rendered == nil {
		return ctx, nil
	}
	m := t.opts.rendered()
	if m.Dropped() {
		return ctx, ErrBlockDropped
	}
	return context.WithValue(ctx, renderedKey{}, m), nil
}

// rendered returns the manifest the call read in [toolset.read], or
// reads it now for a call that reached the tool function another way.
func (t *toolset) rendered(ctx context.Context) (Manifest, bool) {
	if m, ok := ctx.Value(renderedKey{}).(Manifest); ok {
		return m, true
	}
	if t.opts.rendered == nil {
		return Manifest{}, false
	}
	return t.opts.rendered(), true
}

// shown returns the hash the rendered block showed for the entry, and
// whether it showed the entry at all; see [WithRendered]. index counts
// an index entry, whose heading the block showed and whose content it
// did not, as shown. The tool set's own writes since the render stand
// in for what the block showed of the entries they wrote: a write
// leaves the entry as shown at its new hash, and a forget leaves it not
// shown.
func (t *toolset) shown(ctx context.Context, scope Scope, name string, index bool) (string, bool) {
	m, ok := t.rendered(ctx)
	if !ok {
		return "", false
	}
	if st, ok := t.ownWrite(SessionFrom(ctx), m, m.Hash(), scope, name); ok {
		return st.hash, !st.gone
	}
	for _, me := range m.Entries {
		if me.Scope == scope && me.Name == name {
			return me.Hash, true
		}
	}
	if index {
		for _, me := range m.Omitted {
			if me.Scope == scope && me.Name == name && me.Reason == OmitIndex {
				return me.Hash, true
			}
		}
	}
	return "", false
}

// basedWhat says which state the write was built on, when the tools
// know what the block showed: the block's, or, for an entry it did not
// show, the stored one. When the entry changed after the block was
// rendered, the model is told that this write replaced the change, so
// it can read the entry and put back what it needs.
func (t *toolset) basedWhat(stored *Entry, shown string, fromBlock bool) string {
	switch {
	case t.opts.rendered == nil || (!fromBlock && stored == nil):
		return ""
	case !fromBlock:
		return "; built on the stored entry, which the block did not show"
	case stored == nil:
		return "; built on the block, but the entry was forgotten after the block was rendered and this write created it again"
	case stored.Hash != shown:
		return fmt.Sprintf("; built on the block's %s, but the entry changed to %s after the block was rendered and this write replaced that change; read it with %s if the change mattered", shown, stored.Hash, t.reader())
	}
	return "; built on the block"
}

// savedWhat says what the write did to the entry.
func savedWhat(stored *Entry) string {
	if stored == nil {
		return "created"
	}
	return fmt.Sprintf("replaced %d bytes", stored.Size())
}

// metaWhat says what became of the metadata, since a call that leaves
// it out is the one that used to delete it.
func metaWhat(stored *Entry, given, final map[string]string) string {
	switch {
	case len(final) == 0 && (stored == nil || len(stored.Meta) == 0):
		return "no meta"
	case len(final) == 0:
		return "meta cleared"
	case given == nil:
		return "meta kept (" + metaKeys(final) + ")"
	case stored == nil:
		return "meta set (" + metaKeys(final) + ")"
	}
	return "meta replaced (" + metaKeys(final) + ")"
}

func metaKeys(meta map[string]string) string {
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func (t *toolset) patch(ctx context.Context, a patchArgs) (agenttool.Result, error) {
	scope, err := t.scope(a.Scope)
	if err != nil {
		return agenttool.Result{}, err
	}
	if a.OldText == "" {
		if t.archived(scope) {
			return agenttool.Result{}, errors.New("old_text is empty; give the exact text to replace")
		}
		return agenttool.Result{}, errors.New("old_text is empty; give the exact text to replace, or use memory_save to write the entry whole")
	}
	var lastErr error
	for attempt := 0; attempt < patchAttempts; attempt++ {
		cur, err := t.store.Get(ctx, scope, a.Name)
		if err != nil {
			if errors.Is(err, ErrNotFound) && !t.archived(scope) {
				return agenttool.Result{}, fmt.Errorf("%w; memory_save creates an entry", err)
			}
			return agenttool.Result{}, err
		}
		switch n := strings.Count(cur.Content, a.OldText); {
		case n == 0:
			return agenttool.Result{}, fmt.Errorf("old_text does not appear in %s/%s; read the entry with %s and copy the text exactly", scope, a.Name, t.reader())
		case n > 1:
			return agenttool.Result{}, fmt.Errorf("old_text appears %d times in %s/%s; include more of the surrounding text so it appears once", n, scope, a.Name)
		}
		next := *cur
		next.Content = strings.Replace(cur.Content, a.OldText, a.NewText, 1)
		// Conditional on the metadata too: the patch keeps what it read,
		// and a description another session changed since would
		// otherwise be undone under a content hash that did not move.
		c, err := t.store.Put(ctx, next, IfHash(cur.Hash), IfMetaHash(MetaHash(cur.Meta)))
		if err == nil {
			t.noteWrite(ctx, c)
			return wrote(PatchTool, c, "Patched %s/%s (%d of %d bytes) %s", scope, a.Name, len(next.Content), t.store.MaxEntryBytes(), Hash(next.Content))
		}
		if !errors.Is(err, ErrConflict) {
			return agenttool.Result{}, err
		}
		// Another writer changed the entry, its content or its
		// metadata, between the read and the write. The edit is anchored
		// in old_text, so apply it to what the entry holds now.
		lastErr = err
	}
	return agenttool.Result{}, fmt.Errorf("%w after %d attempts; another session keeps changing it, try again", lastErr, patchAttempts)
}

func (t *toolset) forget(ctx context.Context, a forgetArgs) (agenttool.Result, error) {
	scope, err := t.scope(a.Scope)
	if err != nil {
		return agenttool.Result{}, err
	}
	if err := t.fixedForget(scope, a.Name); err != nil {
		return agenttool.Result{}, err
	}
	// The model chose to forget what the block showed it, so the forget
	// holds only while the entry is still that: a save another session
	// made after the render is not forgotten unseen.
	var opts []PutOption
	shown, fromBlock := t.shown(ctx, scope, a.Name, true)
	if fromBlock {
		opts = append(opts, IfHash(shown))
	}
	c, err := t.store.Forget(ctx, scope, a.Name, opts...)
	var ce *ConflictError
	if fromBlock && errors.As(err, &ce) && !ce.Meta {
		return agenttool.Result{}, &forgetChanged{ce, shown, t.reader()}
	}
	if err != nil {
		return agenttool.Result{}, err
	}
	t.noteWrite(ctx, c)
	return wrote(ForgetTool, c, "Forgot %s/%s", scope, a.Name)
}

// forgetChanged is memory_forget's failure when the entry changed after
// the block the model read was rendered. It is the store's
// [ConflictError], told in terms of the block.
type forgetChanged struct {
	*ConflictError
	shown  string
	reader string
}

func (e *forgetChanged) Error() string {
	return fmt.Sprintf("%s/%s changed after the memory block was rendered, from %s to %s, so it was not forgotten; read it with %s, and forget it again if it should still go",
		e.Scope, e.Name, e.shown, e.Have, e.reader)
}

func (e *forgetChanged) Unwrap() error { return e.ConflictError }

// insertEntry creates an entry under a name of its own, from the time
// and the content's hash, taking the next suffix while the name is
// taken: every attempt is a create that must not overwrite, so two
// inserts never collide whatever else writes the scope.
func (t *toolset) insertEntry(ctx context.Context, a insertArgs) (agenttool.Result, error) {
	scope, err := t.insertScope(a.Scope)
	if err != nil {
		return agenttool.Result{}, err
	}
	at := t.opts.now()
	var lastErr error
	for n := 1; n <= insertAttempts; n++ {
		name := InsertName(at, a.Content, n)
		c, err := t.store.Put(ctx, Entry{Scope: scope, Name: name, Content: a.Content, Meta: a.Meta}, IfHash(""))
		if err == nil {
			t.noteWrite(ctx, c)
			return wrote(InsertTool, c, "Inserted %s/%s (%d of %d bytes) %s", scope, name, len(a.Content), t.store.MaxEntryBytes(), c.Entry.Hash)
		}
		if !errors.Is(err, ErrConflict) {
			return agenttool.Result{}, err
		}
		lastErr = err
	}
	return agenttool.Result{}, fmt.Errorf("%w: %d names taken; try again", lastErr, insertAttempts)
}

// insertScope resolves an insert's scope argument among the scopes
// [WithInsert] named.
func (t *toolset) insertScope(s string) (Scope, error) {
	ins := t.opts.insert
	if s == "" {
		if len(ins) == 1 {
			return ins[0], nil
		}
		return "", fmt.Errorf("scope is required; name one of: %s", strings.Join(names(ins), ", "))
	}
	if slices.Contains(ins, Scope(s)) {
		return Scope(s), nil
	}
	if slices.Contains(t.opts.readScopes, Scope(s)) {
		return "", readOnlyError(Scope(s))
	}
	return "", fmt.Errorf("scope %q takes no insert; memory_insert writes %s", s, strings.Join(names(ins), ", "))
}

func (t *toolset) search(ctx context.Context, a searchArgs) (agenttool.Result, error) {
	if strings.TrimSpace(a.Query) == "" {
		return agenttool.Result{}, errors.New("query is empty; give one or more words")
	}
	scopes := slices.Concat(t.scopes, t.opts.readScopes)
	if len(a.Scopes) > 0 {
		scopes = make([]Scope, 0, len(a.Scopes))
		for _, s := range a.Scopes {
			scope, err := t.readScope(s)
			if err != nil {
				return agenttool.Result{}, err
			}
			scopes = append(scopes, scope)
		}
	}
	limit := a.Limit
	if limit <= 0 {
		limit = t.opts.searchLimit
	}
	so := SearchOptions{Any: a.Any, Meta: a.Meta}
	for _, b := range []struct {
		name, value string
		into        *time.Time
	}{{SearchUpdatedAfter, a.UpdatedAfter, &so.UpdatedAfter}, {SearchUpdatedBefore, a.UpdatedBefore, &so.UpdatedBefore}} {
		if b.value == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, b.value)
		if err != nil {
			return agenttool.Result{}, fmt.Errorf("%s %q is not an RFC 3339 time, such as 2026-11-02T19:44:00Z", b.name, b.value)
		}
		*b.into = at
	}
	found, err := SearchWith(ctx, t.store, scopes, a.Query, limit, so)
	if err != nil {
		return agenttool.Result{}, err
	}
	searched := strings.Join(names(scopes), ", ")
	if len(found) == 0 {
		// A search writes nothing, so its result carries no record.
		return agenttool.Text(fmt.Sprintf("No entries in %s match %q.", searched, a.Query)), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s in %s for %q.\n", len(found), plural(len(found), "match", "matches"), searched, a.Query)
	shown := 0
	var unshown []string
	for _, e := range found {
		if shown+e.Size() > t.opts.searchBytes {
			unshown = append(unshown, fmt.Sprintf("%s/%s (%d bytes)", e.Scope, e.Name, e.Size()))
			continue
		}
		shown += e.Size()
		fmt.Fprintf(&b, "\n%s/%s (%d bytes)", e.Scope, e.Name, e.Size())
		if d := e.Description(); d != "" {
			b.WriteString(": ")
			b.WriteString(d)
		}
		b.WriteString("\n")
		b.WriteString(e.Content)
		if !strings.HasSuffix(e.Content, "\n") {
			b.WriteString("\n")
		}
	}
	if len(unshown) > 0 {
		fmt.Fprintf(&b, "\nNot shown, over the %d byte result limit; search for them by name: %s\n", t.opts.searchBytes, strings.Join(unshown, ", "))
	}
	return agenttool.Text(b.String()), nil
}

// readEntry is memory_read: one entry whole, as stored, with its hash,
// so a model can read an entry the block shows as an index entry or
// left out, by name; memory_search cannot promise to find an entry by
// its name, since how it matches is the store's.
func (t *toolset) readEntry(ctx context.Context, a readArgs) (agenttool.Result, error) {
	all := slices.Concat(t.scopes, t.opts.readScopes)
	var scope Scope
	switch {
	case a.Scope == "" && len(all) == 1:
		scope = all[0]
	case a.Scope == "":
		return agenttool.Result{}, fmt.Errorf("scope is required; name one of: %s", strings.Join(names(all), ", "))
	default:
		s, err := t.readScope(a.Scope)
		if err != nil {
			return agenttool.Result{}, err
		}
		scope = s
	}
	e, err := t.store.Get(ctx, scope, a.Name)
	if errors.Is(err, ErrNotFound) {
		return agenttool.Result{}, fmt.Errorf("%w; memory_search finds entries by their words", err)
	}
	if err != nil {
		return agenttool.Result{}, err
	}
	if e.Size() > t.opts.searchBytes {
		return agenttool.Result{}, fmt.Errorf("%s/%s is %d bytes, over the %d byte result limit, so it cannot be read whole here", scope, a.Name, e.Size(), t.opts.searchBytes)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s/%s (%d of %d bytes) %s", scope, a.Name, e.Size(), t.store.MaxEntryBytes(), e.Hash)
	if d := e.Description(); d != "" {
		b.WriteString(": ")
		b.WriteString(d)
	}
	b.WriteString("\n")
	b.WriteString(e.Content)
	if !strings.HasSuffix(e.Content, "\n") {
		b.WriteString("\n")
	}
	// A read writes nothing, so its result carries no record.
	return agenttool.Text(b.String()), nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
