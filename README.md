# agentmemory

Memory for Go agents over
[Open Responses](https://www.openresponses.org): what the agent keeps
between sessions about the user, the project and its own past work, in
a scoped store with an append-only journal, changed only through tools
built with [agenttool](https://github.com/ChristopherDavenport/agenttool),
and rendered into the instructions with a manifest of what the model
was shown. A product wires the block and the tools into its
[agentturn](https://github.com/ChristopherDavenport/agentturn) config;
the loop is never imported here.

- The root module depends on `openresponses`, `agenttool` and the
  standard library.
- `filestore` is the reference store: one Markdown file per entry,
  which a person can open, edit, diff and commit. It imports the root
  package and the standard library.
- `sqlite` is a nested module on `modernc.org/sqlite` with full-text
  search.
- `server` is a nested module that serves a store's tools over MCP, and
  the command `agentmemory-mcp`.
- `storetest` is the conformance suite every store passes.

The contract, in terms a program in any language can implement, is
[RFC 0001: Agent Memory](docs/rfcs/0001-agent-memory.md): entries and
scopes, the store and its conditional writes, the journal and lost
updates, the tools, the rendered block and its manifest, and the
`agentmemory:render` and `agentmemory:write` session records. The
filestore format, `docs/filestore-format.md`, is its Annex A.

## Install

```sh
go get github.com/ChristopherDavenport/agentmemory
go get github.com/ChristopherDavenport/agentmemory/sqlite   # optional
go get github.com/ChristopherDavenport/agentmemory/server   # optional
```

Go 1.26 or later.

## The shape

An `Entry` is one remembered thing: a kebab-case `Name` unique within
a `Scope` (products define the scopes; `user`, `project` and `session`
are the conventional three), Markdown `Content` bounded by the store's
limit (4 KiB by default), and `Meta` such as a description. A `Store`
holds entries and a journal of every change:

```go
type Store interface {
	Get(ctx context.Context, scope Scope, name string) (*Entry, error)
	List(ctx context.Context, scope Scope) ([]Entry, error)
	Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error)
	Forget(ctx context.Context, scope Scope, name string, opts ...PutOption) (*Change, error)
	Search(ctx context.Context, scopes []Scope, query string, limit int) ([]Entry, error)
	Journal(ctx context.Context, after uint64) iter.Seq2[Change, error]
	MaxEntryBytes() int
}
```

`Put` creates or replaces the whole entry and is the store's only
write, so the journal is a list of full states, each with its hash. It
returns the journal record it appended, so a write can be recorded
beside the call that made it.
`IfHash(h)` makes a `Put` conditional on the stored hash, `""` meaning
the entry must not exist, so a write built on a stale read fails with
`ErrConflict` instead of clobbering. `Forget` writes a tombstone that
keeps the last content, and takes `IfHash` and `IfMetaHash` the same
way, so a caller that read an entry and decided to forget it forgets
that state and not a save that landed in between. Every `Change` carries a `Seq` that orders the
journal within the store, the `Session` that wrote it, from
`WithSession(ctx, id)`, and two hashes: `Replaced`, the state the write
landed on, which chains the records, and `Prev`, the state it was built
on, which the caller names with `IfHash` or, without making it a
precondition, with `BasedOn`. A record whose `Prev` is not its
`Replaced` is a write composed from a state another writer had already
replaced, and `LostUpdates(ctx, store, after)` lists them from any
cursor, past a damaged record, with the records that break the chain,
so an auditor can say what a session discarded. `LastSeq(ctx, store)`
is the journal's last sequence number, from a store that answers it
(`LastSeqer`, which every store here is) without reading the journal.
`WithBatch(ctx, id)` names the piece of work a write belongs to, a
background pass say, on its record's `Batch`, and `Undo(ctx, store,
prefix)` takes back the latest batch of a kind that still has something to
take back, leaving each entry something else wrote since. Content over the bound is
refused with a `SizeError` naming the attempted size, the limit and
what the entry holds now.

## Wiring

```go
mem, err := filestore.Open(filepath.Join(home, "memory"))
scopes := []agentmemory.Scope{"user", "project"}

block, manifest, err := agentmemory.Render(ctx, mem, scopes)
var recorded *agentmemory.Manifest // the last manifest this session wrote
var shown atomic.Pointer[agentmemory.Manifest]
shown.Store(&manifest)
memTools := agentmemory.Tools(mem, scopes,
	// memory_save names what the model was shown as its base.
	agentmemory.WithRendered(func() agentmemory.Manifest { return *shown.Load() }))
cfg := agentturn.Config{
	Model:        client,
	Instructions: prompt + "\n\n" + block + "\n\n" + agentmemory.Usage(),
	Tools:        append(tools, memTools...),
	// The freshest state each turn. Not a Transform: a Transform
	// cannot reach the instructions and what it injects is not
	// recorded.
	BeforeModelCall: func(ctx context.Context, req *openresponses.Request) error {
		b, m, err := agentmemory.Render(ctx, mem, scopes)
		if err != nil {
			return err
		}
		req.Instructions = prompt + "\n\n" + b + "\n\n" + agentmemory.Usage()
		shown.Store(&m)
		// Record the manifest when it has moved. The render is a pure
		// function of the store and the bounds, so most turns produce
		// the manifest the turn before produced, and the recorder
		// compares nothing for an annotation. After the first, only
		// what moved: a delta on the one before.
		if recorded != nil && m.Hash() == recorded.Hash() {
			return nil
		}
		ns, data := m.Record() // agentmemory:render, and the JSON
		if recorded != nil {
			ns, data = m.RecordSince(*recorded)
		}
		recorded = &m
		return rec.Annotate(ctx, ns, json.RawMessage(data))
	},
}
ctx = agentmemory.WithSession(ctx, sessionID) // attributes the journal
```

The module never imports the loop or the session format, so the call
that writes the entry is the product's; the namespace and the bytes are
the module's, through `ManifestNS` and `Manifest.Record`, so a reader
of the session recognises the entry without knowing the product. Each
omission in the manifest carries its scope, name, size and reason, so
the record says what the model was not given and why: `OmitBudget` for
an entry the block's bound left out, and `OmitBlock`, which a product
writes itself, for every entry of a turn on which it had no room for
the block at all.
`Manifest.RecordSince` writes a later manifest as a delta on the one the
session last recorded, the entries that moved and a keep for each run
that did not, so under a memory past its bound a write costs the entry
it touched rather than every entry again; `ApplyManifestRecord` folds a
record of either form onto the manifest in force. Where two agents with
their own memories take turns in one session, the manifest in force at
a hand-back is the other agent's, which shares nothing with this one's,
so each agent records on its own last manifest instead when that is the
smaller delta, and a reader folds with a `ManifestFold`, which resolves
a delta on any of the last `ManifestFoldDepth` distinct manifests in
force. `ApplyManifestRecord` refuses such a delta, so a writer uses one
only once its session's readers fold with `ManifestFold` (v0.0.9). A
writer that has folded the session's path and kept no manifest of its
own, after a restart, records `fold.Record(m)`: the smallest of the
whole record and the delta on each manifest the fold holds.

`Render` produces the block: a title, one section per scope, one
heading per entry with its size and the limit and its description, then
the content, and last a line with the counts and the budget. The
content is verbatim but for its headings: memory is text a model wrote,
possibly from text an attacker wrote, so a heading of level one to three
inside it is written at level four and a setext underline is escaped,
outside code fences, and an entry cannot open a scope or an entry of
its own. Each part carries `Trust`, agentsession's labels: an entry is
`untrusted` unless `WithScopeTrust` says a scope is people's alone, and
`memory_search` declares the same of its output (`WithSearchReads`).
`MaxTotalBytes` (32 KiB by default) bounds the block itself, headings,
descriptions and that last line included, and the line reports the
block's own size. The block never comes out over it: a bound under one
byte, or under what the title, that line and a heading per scope take,
is refused with `ErrBudget`, so a product sharing one budget among
instruction layers leaves memory out when its share reaches zero. The line is last because every write changes it, and
the instructions are the prefix a provider caches: a write keeps every
entry before the one it touched in the cached prefix. An
entry whose rendered form does not fit is skipped and the next is
still considered, so one large entry cannot hide the small ones after
it; what was left out is listed under its scope so the model knows what
`memory_search` can fetch. Every scope shares the one bound, in the
order given, so a full scope starves the scopes after it;
`WithScopeMaxBytes(scope, n)` caps what one scope's entries may take
inside the bound, so a growing scope of facts about the environment
cannot push the user's preferences out of the block.
`WithScopeIndex(scope)` renders a scope as an index: each entry is its
heading line alone, with its description or its first non-blank line,
and the model reads one whole with `memory_read`, which `Tools` offers
when given `WithIndexScopesOf(renderOpts...)`, the render's own
options, or `WithIndexScopes` with the same scopes (or `WithRead`, to
offer it anyway); pass the same options to `Usage`. The block names
`memory_read` whenever it renders an index, so derive the tool options
from the render's. The manifest lists
those entries as omitted with the reason `index`. The output is determined by the store's
state and the bounds alone, so an unchanged store renders the same
bytes, and the `Manifest` lists what the block held and omitted, by
scope, name, hash, size and, for an omission, the reason, for the
session's provenance.

```
# Memory

## user

### style (28 of 4096 bytes) — How the user likes answers

Short answers.

Code in Go.

### timezone (13 of 4096 bytes)

Europe/London

Entries: 2 shown, 0 omitted. Block: 250 of 32768 bytes (32518 free). Entry limit: 4096 bytes.
```

`RenderParts` returns the same block as its parts, `Part{ID, Text}`,
which `JoinParts` joins with one blank line, `PartSeparator`, the rule
agentsession joins instructions parts by. The title is `memory`, each
scope heading `memory/<scope>`, each entry `memory/<scope>/<name>`
(`PartID`), a scope's omission line `memory/<scope>:omitted`, and the
last line `memory:summary`. A product that records its instructions as
parts, through agentturn/session's `WithInstructionsParts`, gives
agentsession the memory parts beside its own, and a write to one entry
is recorded as that entry's part and the last line, the rest by hash;
the manifest's omissions, named with `PartID`, are its omitted parts,
each with the `size` agentsession means, the bytes the part would have
added: `len(EntryPart(e, bound).Text) + len(PartSeparator)`.

## The tools

`Tools(store, scopes)` returns four tools, a fifth, `memory_read`, with
`WithIndexScopes` or `WithRead`, and `memory_insert` with `WithInsert`,
restricted to the scopes the
product allows. The list is in each tool's schema as an enum on
`scope`, not only in its description, and with more than one scope
`scope` is required, so a call that omits it is an error the model can
read rather than a write into whichever scope the product listed
first. With one scope there is nothing to choose and the argument may
be left out. A scope outside the list is an error the model sees.

`WithReadScopes(scopes...)` adds scopes the model may read and not
write, such as project rules the product renders for the model to
follow: `memory_search` names them in its enum and searches them when
a call names no scope, so what the block omitted from them is
reachable, and the three writers refuse them with `scope <name> is
read-only`, which their descriptions state.

`WithFixedNames(scope, names...)` fixes a scope's entry names, as
Letta's `persona` and `human` blocks are: `memory_save` refuses any
other name there and `memory_forget` refuses those, each saying which
entries are fixed. `WithInsert(scopes...)` adds `memory_insert`, which
keeps a passage under a name the tool gives it, `InsertName`: the UTC
time to the second and the first eight hex digits of the content's
hash, `20261102-194400-1a2b3c4d`, with `-2`, `-3` and on when that name
is taken. It creates with `IfHash("")`, so an insert never overwrites,
and the result names the entry. Names sort by time, and the block
renders in name order, so under the budget the newest inserts are the
ones left out. `WithArchive(scopes...)` says which of the writable scopes
the block leaves out: `memory_save`, which replaces an entry whole, refuses
them, since the model was shown none of their entries, and the other
writers take them. `ArchiveScope(scope)` is the usual name of the archive
beside a scope, and `ProjectScope(base, key)` that of a project's scope in a
store that holds several.

The tools carry `agenttool.Annotations`, so a host can approve the
search without asking: `memory_search` and `memory_read` are
read-only, `memory_save` and
`memory_forget` destructive, `memory_patch` neither, and none is
open-world.

| tool | arguments | does |
|---|---|---|
| `memory_save` | `scope`, `name`, `content`, `meta` | create, or replace whole |
| `memory_patch` | `scope`, `name`, `old_text`, `new_text` | replace one exact occurrence |
| `memory_forget` | `scope`, `name` | write a tombstone |
| `memory_search` | `query`, `scopes`, `limit` | find entries the block omits |
| `memory_read` | `scope`, `name` | read one entry whole, with its hash |
| `memory_insert` | `scope`, `content`, `meta` | create under a name the tool gives |

Each write's result carries the journal record it produced as
`WriteRecord` in `agenttool.Result.Details`, which the model never
sees and a recorder writes beside the call under `WriteNS`
(`agentmemory:write`), so a session says which write produced the
memory and with what sequence number, hash and session.

`memory_save` replaces the entry, but a call that leaves `meta` out
keeps the metadata the entry has rather than deleting the description
the block and the index show; `{}` clears it, and the result says which
happened, what it replaced and what the write was built on. Its write
is anchored with `BasedOn`, so two channels that save one entry from
one state leave a journal `LostUpdates` can report. The model composed
the content from the block, not from the tool's read, so a product
passes `WithRendered` with the manifest of the block it last sent: the
save is then based on the hash the block showed, a write another
session made after the render is a lost update the journal reports,
and the result tells the model the entry had changed. Under the same
option `memory_forget` forgets an entry the block showed only while it
holds the hash the block showed (`Forget` with `IfHash`), an index
entry included, and fails, saying the entry changed, when it no longer
does. What the block showed a session follows that session's own
writes (`WithSession` on the call's context) until its next render, so
the model's own save is not taken for a change since, and another
session's write never is; a call without a session is held to the
block's hashes alone. One tool set may serve several sessions, as long
as `WithRendered`'s function returns each one's own manifest.

A product that leaves the block out of a request, when its share of an
instruction budget runs out, withholds the writers (`WriteTools()`)
from that request and refuses a call of one where it decides the call,
before its policy asks anyone: `CheckWrite(manifest, tool)` returns
`ErrBlockDropped` when the manifest says the block was left out whole
(`Manifest.Dropped`). The product records `Manifest.LeaveOut()` of the
manifest it would have shown, which sets `LeftOut`, the record's
`dropped`, so a block left out over an empty store is told from one
shown empty. Under `WithRendered` the writers refuse such a
call again when it runs, before anything else is checked, for a call
decided before the block was left out.

`memory_patch` is the tool the model is told to prefer for an edit: the
call is the size of the change, and the edit is anchored in the stored
text, so an edit whose anchor another session removed fails out loud
and two sessions patching one entry keep both edits; the tool reads,
patches and puts with `IfHash`, retrying on a conflict. `memory_search`
returns five entries and 16 KiB by default, because a tool result
stays in the transcript where the block is replaced each turn.

A store may support search options beside the query (`Searcher`):
`any`, an entry holding any word rather than every word, ranked by the
store; `meta`, entries whose metadata holds given values; and
`updated_after` and `updated_before`, exclusive bounds on when an entry
was last written. `SearchWith(ctx, store, scopes, query, limit, opts)`
refuses an option the store does not support with `ErrUnsupported`
rather than ignore it, and `memory_search` offers an argument for each
option its store supports and none for the others. Every store here
supports all four; the in-memory store and filestore rank `any` by how
many of the words an entry holds, sqlite by bm25.

## Stores

`filestore.Open(dir)` keeps one directory per scope, one `<name>.md`
per entry with a frontmatter of `name`, `updated` and the meta, an
`INDEX.md` per scope, and one `journal.jsonl` at the root with the
cursor `.state.json` beside it:

```
memory/
  journal.jsonl
  .state.json
  user/
    INDEX.md
    style.md
```

Writes are atomic and serialised by a lock file that names its
holder, is taken over when the holder is dead on the same host, and is
waited for only so long as one holder may keep it, and ten times that in
all (`ErrLocked`, `LockHolder`, `BreakLock`); where the platform has `flock(2)` the writers
take turns, so a busy one does not starve the rest. The
takeover is exclusive: one writer of the several that find a dead
holder's lock removes it, so no two writers hold the store and take the
same sequence number.
`Reconcile` journals what a person changed by hand, reading the
journal from the cursor in `.state.json` rather than whole, so a turn
does not pay for the store's whole history. It still opens every
entry file to notice an edit, so its cost grows with the number of
entries, a few milliseconds at five hundred, which a product that
reconciles before every render pays on every turn. And a write records the
person's version of the entry it is about to replace, under
`Source: "reconciled"` and no session, because once the agent has
written, the file and the journal agree again and no later `Reconcile`
could tell that anything was there. The directory is a format a
second program may read and append to: `docs/filestore-format.md`
specifies the layout, the entry file, the journal record, how a record
is numbered and chained, the lock, and how a torn tail is read, and a
test holds the package to the document's examples. `sqlite.Open(path)`
keeps the same rows and the same journal lines in one database and
searches an FTS5 index in relevance order. `NewMemStore()` is the
in-memory store. All three pass `storetest.Run`.

## Over MCP

`server.New(name, version, store, scopes...)` is an MCP server of the
store's tools, and the command serves a `filestore` over stdio:

```sh
agentmemory-mcp -dir ~/.memory -scope user -scope rules=ro -scope user-archive,archive -project .
```

The scopes and what may be done in each are fixed at the start: `rw`,
`ro` (`memory_search` and `memory_read` alone) and `append`
(`memory_insert` beside them: an entry is added and never changed or
removed). `archive` marks a scope a host searches and does not show, which
`memory_save` does not write. `-project` adds a directory's project,
`ProjectScope` of its base name and its absolute path, and the archive
beside it. The command journals at the start what a person changed by hand
(`Reconcile`). It makes the store private, and refuses one other users of
the machine can read unless given `-shared`, for a store kept in a
repository.

A client that renders nothing still tells its model what is remembered,
if it shows it the server's instructions, as Claude Code does:

```sh
claude mcp add memory -- agentmemory-mcp -dir ~/.memory -scope user -project .
```

They say how to use the tools and list the entries by name and
description, a scope at a time and the latest written first, in at most
4 KiB, which is what Claude Code shows of them; past that the list is cut
and says so. They are written when the server is made and do not change with
the store; the tools always read the store as it is.

The tools cross as they are in process, their schemas, annotations, flow and
replay claims with them, and each write's record under
`agentmemory:write`. The record and the claims are the server's word, so a
client that is agenttool's `mcpclient` takes neither unasked. A host asks for
them of a server it started or trusts:

```go
remote, err := mcpclient.Connect(ctx, transport,
	mcpclient.WithRecords(agentmemory.WriteNS), // which write was the conversation's own
	mcpclient.WithClaims(),                     // the flow and replay of each tool
)
```

Without the first a write leaves no `agentmemory:write` record in the
session, and the host cannot tell its own write from another's. Without the
second `memory_search` counts as a tool that sends and whose replay is
unknown, where in process it neither sends nor changes anything. A call the schema refuses, one naming a scope that is
read-only say, is refused in the MCP server's words rather than the
tool's. Nothing here decides whether a call may run; that is the host's.

A host that shows its model a memory block reads the resource
`memory://snapshot`, a `Snapshot` as JSON: each scope with its access and
its entries whole, an archive without them. It renders the block itself,
as it does over a store, so the budget, the place and the trust of the
text stay the host's. With a write it may send, in the call's `_meta`
under `CallMetaKey`, the hash of the entry as its model was shown it: a
write over anything else is refused and the model told to read the entry
again. The model sees no argument for it. In process a `memory_save` over
a change lands and reports it (`WithRendered`); over the wire it does not
land. The same `_meta` names the session the write is journaled under. The
host puts a `CallMeta` on a call's context with `WithCallMeta`, and its
client's sending middleware puts what `CallMetaFrom` finds there under
`CallMetaKey`.
A host that sends none has the tools without the condition. A save of an
entry the model was not shown, for one the budget left out or another agent
has just made, carries no condition: it replaces what is there, as it does in
process, so a model that means to add to such an entry reads it first. The
in-process tool says in its result that the entry was not shown, or that it
changed since; the served one is not told what the block held and says
neither.

What a served store does not give: its journal (`Journal`, `LastSeq`), so no
`LostUpdates`, no `Undo` and no background pass that resumes from a cursor or
consolidates what sessions wrote; a `Get` for the host, which has the
snapshot; and the names in an archive, which `memory_search` alone reaches.
A host that needs one of them opens the store itself.

The command is in a module with a `replace`, which `go install
pkg@version` refuses: build it from a checkout.

## Development

```sh
make check    # gofmt, tidy, vet, deps, staticcheck, govulncheck, race tests, every module
```

`Render` has golden fixtures under `testdata/render/`; regenerate with
`go test . -update` and review the diff. See `CONTRIBUTING.md`.

## License

MIT. See `LICENSE`.
