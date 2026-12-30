# Changelog

All user-visible changes to this library. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
uses [Semantic Versioning](https://semver.org/); before v1.0.0 minor
versions may break the API.

## v0.0.18 - 2026-12-29

- Added: `Change.Batch`, the journal record's `batch`: the piece of work a
  write belongs to, one background pass say, from `WithBatch` on the
  context. `Undo(ctx, store, prefix)` takes back the latest batch whose name
  begins with prefix and that still has something to take back: each entry
  goes back to the content and metadata it held before, and one that
  something else wrote since is left and named. Breaking for a store elsewhere:
  `storetest` holds it to recording the batch, as RFC 0001 draft 0.6 does.
- Added: `WithArchive(scopes...)` says which writable scopes the block leaves
  out. `memory_save` refuses them.
- Fixed: the served tools' `memory_save` replaced an entry of an archive
  given `rw`, which its model was never shown. The server names its archives
  with `WithArchive`; in process a product does.
- Added: `ProjectScope(base, key)` and `ArchiveScope(scope)`, the names dax
  gives a project's scope and an archive, so that another program finds the
  same memory.
- Added: `server.New` gives instructions, for a client that shows its model
  a server's: how to use the tools, and an index of the entries by name and
  description, at most 4 KiB.
- Added: `agentmemory-mcp -project <directory>` serves the scope of a
  directory's project and its archive.
- Changed: `agentmemory-mcp` journals at its start what a person changed by
  hand, and makes a new store private. It refuses a store other users of the
  machine can read; `-shared` serves it.
- Security: `filestore` made `journal.jsonl`, which holds the content of
  every entry, readable by every user of the machine where the directory
  was, beside entry files only their writer can read. It is made for its
  writer alone, and an older one is made so at the next write, when it is
  that user's own file. So `-shared` lets other users into the directory,
  to the names in it and to files a person or a checkout put there; what the
  store writes itself, entries and journal, no other user reads.
- Fixed: `agentmemory-mcp` names its version to a client (`serverInfo`), where
  it was empty.

## v0.0.17 - 2026-12-28

- **Breaking.** The module requires Go 1.26 (was 1.25), as openresponses
  does from v0.0.28. A module that requires this one has to declare Go 1.26
  too.
- Dependencies: agenttool v0.0.52, up from v0.0.32; agenttool/mcpclient and
  agenttool/mcpserver v0.0.52, up from v0.0.51; agentturn v0.0.68, up from
  v0.0.45; openresponses v0.0.28, up from v0.0.22. agentturn is a dependency
  of a test alone.

## v0.0.16 - 2026-12-27

- Added: the nested module `server`, a store's tools over MCP:
  `server.New(name, version, store, scopes...)`, each scope's
  `Access` `ReadWrite`, `ReadOnly` or `AppendOnly`, an archive or not, and the command
  `agentmemory-mcp`, which serves a filestore over stdio. No new tool.
- Added: `Snapshot`, a served store's scopes and entries as data, which
  the server gives as the resource `SnapshotURI` for a host to render, and
  `CallMeta`, what a host adds to a write under `CallMetaKey` in `_meta`:
  the session it is journaled under, and the hash its model was shown, over
  anything but which the write is refused. `WithCallMeta` and `CallMetaFrom`
  carry it on a call's context, for the client that sends it.
- Fixed: filestore writers in several processes take turns, by an flock(2)
  on the store's directory where the platform has one. The one that had just
  written took the lock again while the others slept, and of eight writers
  that did not pause one put in six failed with `ErrLocked`. The lock file is
  as it was, so a writer of an older version is excluded as before.
- Changed: filestore's lock timeout (`WithLockTimeout`) is how long one
  holder may keep the lock. A write waits on while the lock passes from
  writer to writer, on every platform, for ten times the timeout at most.
  `ErrLocked` means a holder that does not let go, or a store that busy, and
  then names the store and the time.
- Dependencies: `server` requires agenttool, `mcpclient` and `mcpserver`
  v0.0.51.

## v0.0.15 - 2026-12-05

- Dependencies: requires agenttool v0.0.32, up from v0.0.28,
  openresponses v0.0.22, up from v0.0.21, and agentturn v0.0.45, up from
  v0.0.35 (its tools' integration test); `sqlite` requires the same
  agenttool and openresponses.

## v0.0.14 - 2026-11-15

### Changed

- RFC 0001 is draft 0.5. §6.8 gains the rule a writer has always
  followed: a tool told what the block showed reads it once per call,
  before it reads or writes the store, and takes every check and base
  of the call from that one reading (#58). `WithRendered` says so: its
  function is called once per writer's call, before any store call, on
  success, refusal and a failed schema alike, so a product may give a
  turn's write lock back on that call, as agentkit does. A host that
  unwraps a tool and executes the tool inside skips the read, as it
  skips the schema check; that path is outside the promise. A test pins
  the order with a store that logs its calls.
- The record of each session's own writes under `WithRendered` holds
  the 1024 sessions that wrote through the tool set most recently, and
  drops the one that wrote least recently past that (#57). A session's
  record otherwise ended only when that session called again, so a
  tool set serving a session per caller, as dax `serve -a2a` runs every
  A2A caller on one kit, kept one per caller for the life of the
  process. A dropped session is checked as a call without a session
  is. For an entry the block showed it is held to the block's hashes:
  its next save of one it wrote says the entry changed after the render
  and `LostUpdates` reports its own write as lost, and its forget of one
  is refused as changed since the render, so no change of such an entry
  goes through unseen. For an entry the block did not show, one the
  session created or inserted after the render, its forget is
  unconditional and its save is based on the stored entry, so a change
  another session made to it in between is forgotten or replaced
  unreported, as for a call without a session.
- RFC 0001 §6.8's rule that a session's record ends at its next render
  now binds as a tool set can keep it (#57): one that cannot tell two
  renders of one hash apart MUST end the record when the manifest's
  hash changes, and SHOULD number renders so a return to an earlier
  hash ends it too. Draft 0.4 said it ends even then, which the
  reference does only for the renders `Render` numbered, not for a
  manifest decoded from a record or folded. §6.8 also lets a tool set
  bound its records and says what a dropped one costs.
- `Tools` panics with a message naming `WithIndexScopesOf` when the
  render options it was given index a scope that is neither a writable
  nor a read scope (#57). It still panics: that index would send the
  model to `memory_read` for entries it cannot read (§6.11), and
  agentkit recovers a `Tools` panic as an error.
- `Manifest` says, and so does this line, that two renders of one store
  state are equal by `Manifest.Hash` and by their recorded bytes but
  not by `reflect.DeepEqual`, since v0.0.13's unexported render number
  differs; `go-cmp` needs `cmpopts.IgnoreUnexported(Manifest{})` and
  panics without it (#57).

### Dependencies

- openresponses v0.0.20 to v0.0.21, in the root module and in
  `sqlite`. No API of this module changes with it.
- `sqlite`: modernc.org/sqlite v1.59.0 to v1.62.0 (libc v1.80.1, the
  pin agentsession's sqlite module uses). It needs Go 1.26, so the
  `sqlite` module declares `go 1.26.0`; the root stays on `go 1.25` and
  CI tests it alone on 1.25.x, with every module on 1.26.x and stable.

## v0.0.13 - 2026-11-15

### Added

- A scope can render as an index (#55). `WithScopeIndex(scope)` renders
  each of its entries as the heading line alone, the name, size and
  limit, then the description or, without one, the content's first
  non-blank line, neutralised and cut to 120 bytes with `…`; the
  content is not shown. The scope's heading adds `Index: each entry's
  content is not shown; read one whole with memory_read.` An index
  entry is packed against the bound and the cap by its own bytes, and
  the manifest lists it under `Omitted` with the new reason
  `OmitIndex` (`index`), so `memory_save` bases a save of it on its own
  read, `Dropped` is unaffected and the manifest hash moves between an
  index and a full render. `testdata/render/index.*` is its fixture,
  and a render input's `index` lists the index scopes.
- `EntryPartFor(e, bound, opts...)` gives the part an entry renders as
  under a render's options, its index entry part in an index scope, so
  a product sizes an index scope's entry left out over the budget by
  the part it would have added (§8.1) (#55). A product that records the
  manifest's omissions as instructions omitted elements skips the
  `OmitIndex` ones: they are in the block, as parts under the same ID.
- `memory_read` (`ReadTool`) reads one entry whole by scope and name,
  from the writable and the read scopes: its content as stored, its
  size against the bound, its hash and its description (#55).
  `memory_search` cannot stand in for it, since how a search matches is
  the store's. It is read-only, safe to replay, reads what
  `memory_search` reads (`WithSearchReads`), stays when the block is
  left out, writes nothing, refuses an entry over the search result
  bound, and is not one of `WriteTools()`. `Tools` offers it, after
  `memory_search`, only under the new `WithIndexScopes(scopes...)`,
  which names the scopes the product renders as an index, or
  `WithIndexScopesOf(renderOpts...)`, which takes them from the render
  options so the block names `memory_read` exactly when the tools offer
  it, or `WithRead()`, which offers it anyway (a host that leaves the block
  out, as it keeps `memory_search`). A tool set with neither is the
  four tools it was.
- RFC 0001 draft 0.4: §7.2 gains index entry parts and the index note,
  with the rule (a renderer MAY render a scope as an index; the
  manifest MUST list each index entry under `omitted` with reason
  `index`; a product that does MUST offer `memory_read`); §7.1, §7.4
  and §7.5 take the index scopes as an input, §7.6 the reason, §8.1
  records an index entry as a part rather than an omitted element;
  §6.1, §6.10 and a new §6.11 define `memory_read` and when it is
  offered.

### Changed

- **Breaking:** `Store.Forget` takes put options,
  `Forget(ctx, scope, name, opts ...PutOption)`, in `MemStore`,
  `filestore` and `sqlite` (#53). Under `IfHash` or `IfMetaHash` a
  forget is conditional, as a `Put` is: a live entry whose hash or
  metadata hash is not the one named fails with `ErrConflict`, a
  `ConflictError`, and nothing is written; the check and the tombstone
  are one step under the store's write lock or transaction. A missing
  entry is still `ErrNotFound`, and `BasedOn` does nothing on a forget.
  A store outside this repository adds the parameter; a caller that
  reads an entry, compares its hash and forgets it passes
  `IfHash(seen)` instead, so a save landing in between is not
  forgotten. `storetest` has a `ForgetIf` case.
- Under `WithRendered`, `memory_forget` forgets an entry the block
  showed, whole or as an index entry, only while it holds the hash the
  block showed (#53). When it changed after the render, the call fails
  with `<scope>/<name> changed after the memory block was rendered,
  from <shown> to <held>, so it was not forgotten; read it with
  <reader>, and forget it again if it should still go`, which unwraps
  to the `ConflictError`. An entry the block did not show, and a tool
  set without `WithRendered`, forget as before. The tool's description
  says so under the option.
- Under `WithRendered`, what the block showed a session of an entry
  follows that session's own writes until that session's next render
  (#53): a
  second save of an entry in one turn is built on the model's first,
  not reported as a lost update, and a save then a forget is not
  refused. The record is per session, `SessionFrom` the call's
  context, so one tool set serving several sessions never takes one
  session's write for what another was shown; a call without a session
  records nothing and is held to the block's hashes alone. A render
  ends the record even when its manifest hashes as an earlier one:
  `Render` numbers each render outside the manifest (not recorded, not
  hashed), and a manifest decoded from a record falls back on its hash.
- `Usage` takes the tool options, `Usage(opts ...ToolOption)`, and names
  `memory_read` when they offer it (#55). `Usage()` is the paragraph it
  was; a caller that held `Usage` as a `func() string` value adapts.
- A message that sends the model to read an entry by name names
  `memory_read` when the tool set offers it and `memory_search`
  otherwise: memory_forget's conflict, memory_patch's missing
  `old_text` and its description, and memory_save's note that the
  entry changed after the render (#55).
- In a block that renders a scope as an index, the summary counts index
  entries apart, `Entries: <n> shown, <i> indexed, <k> omitted.`, and an
  omission line says `fetch with memory_read:` (#55). A block without an
  index scope renders byte for byte as before.
- RFC 0001 draft 0.4: §3.4 gains the conditional forget (if-hash and
  if-meta-hash, *conflict*, one step with the tombstone), §3.3 and
  §3.7 name the forget beside the put, §6.4 and §6.8 the tool's
  condition on the block's hash and the model's own writes, §7.2 the
  index forms of the summary and the omission line, and the bindings
  and conformance follow; "Changes since 0.3" lists the forget as
  breaking.

### Fixed

- `filestore` no longer reports a live entry as not found when a write
  replaces its file during the read (#54). The write's rename could
  land between a reader's open and its check of the name, which the
  read took for a link swapped in, so `Get` answered not found, and
  `List`, `Search` and `Render`, which read through the same path,
  left the entry out, a render leaving it out of the block and its
  manifest. The read now opens the name again, up to eight times, when
  the file opened and the file named are both regular files with one
  name that differ; a link, a hard link or anything irregular is still
  refused. A name replaced on every attempt fails the read with an
  error, so `Get`, `List`, `Search` and `Render` fail out loud rather
  than drop the entry. Reads still take no lock.
- RFC 0001 is draft 0.4. §3.7 gains the rule: a read of an entry live
  before and after a concurrent write returns it, old or new, and never
  reports it absent. Annex A says a reader opens again when a rename
  lands between its open and its check. A new section 15, "Changes
  since 0.3", lists it; the sections after it are renumbered (Changes
  since 0.2 is 16, Changes from draft 0.1 is 17, Decisions 18).

### Dependencies

- openresponses v0.0.18 to v0.0.20, in the root module and in
  `sqlite`. No API of this module changes with it.

## v0.0.12 - 2026-11-03

### Added

- A write in a turn whose block was left out is refused before anyone
  is asked (agentkit#95). `Manifest.Dropped` reports a manifest that
  records a block left out whole (`LeftOut`, or, for a record written
  before it, no entries and every omitted entry with `OmitBlock`); `WriteTools()` names the writers, `memory_save`,
  `memory_patch`, `memory_forget` and `memory_insert`; and
  `CheckWrite(manifest, tool)` returns `ErrBlockDropped` for a writer's
  call under such a manifest, for a product's decision hook to refuse
  the call before its policy asks a person or a reviewer. The message
  the model reads is `the memory block is not shown this turn, so
  memory cannot be changed: a write could replace an entry you have
  not seen; memory_search still reads it`.
- RFC 0001 is draft 0.3: §6.8 gains the rule (a product SHOULD NOT
  offer the writers in a request it left the block out of, MUST refuse
  a writing call made anyway where it is decided, and the tools refuse
  it again when they run), the bindings and conformance name it, and a
  new section 15, "Changes since 0.2", lists it; the sections after it
  are renumbered (Changes from draft 0.1 is 16, Decisions 17).
  `testdata/dropped.json` is its fixture.

- `Manifest.LeftOut`, the record's `dropped`, says the product left
  the whole block out, and `Manifest.LeaveOut()` builds that manifest
  from the one the block would have shown: every entry and omission
  under `Omitted` with `OmitBlock`, and the flag set. The whole record
  and a delta carry `dropped` when it is set, a delta its own and never
  its base's (`RecordSince` records whole when either manifest has the
  flag, so a reader older than this release never meets it in a delta
  or as a base hash), and `Manifest.Hash` ends with `x block\n` then, so a
  block left out over an empty store hashes apart from one shown empty
  and is recorded. A manifest without the flag records and hashes as
  before. `testdata/manifest/left-out.json` folds it.

### Changed

- A writer reads `WithRendered`'s manifest once per call: the refusal
  of a write in a turn whose block was left out and the base
  `memory_save` takes come from that one read.
- Under `WithRendered`, every writer refuses a call with
  `ErrBlockDropped`, before the read-only scope check and the schema
  check and without writing, when the manifest the product returns
  records a block left out whole. Before, a save under such a manifest
  was based on its own read and went through.

## v0.0.11 - 2026-11-03

### Added

- RFC 0001, agent memory
  (`docs/rfcs/0001-agent-memory.md`), draft 0.1. It states the contract
  as v0.0.10 holds it in language-neutral terms: entries, scopes and
  names, the store and its conditional writes, the journal with its
  sequence, chain, forks and damage, the tools, the rendered block with
  its parts, budget and manifest, and the `agentmemory:render` and
  `agentmemory:write` session records with the manifest delta and fold.
  The rules #46, #47, #48 and #49 will add are marked "Changes" with
  their issue, the Go binding is a table, and an appendix lists the
  places the code and the documents disagree. `docs/filestore-format.md`
  is its Annex A and stays at its path.
- RFC 0001 draft 0.2 states the contract after this release's changes:
  the rules of #46–#49 as current; the answers to draft 0.1's eight
  open questions; one sequence rule; reads that refuse a non-name and
  do not validate; white space and lowercasing defined; every tool's
  schema, annotations with idempotence, and flow; neutralised headings
  and trust labels on parts; the metadata hash; element presence and a
  `base` of `null`; redaction of the session records; a journal
  without its start; the links rule; and the JSON fixtures as the
  conformance corpus. Appendix B says how each of the eleven
  inconsistencies was resolved and lists agentkit's follow-ups.

- `Entry.MetaHash`, `MetaHash(meta)` and `IfMetaHash(h)`: the hash of
  an entry's metadata, which every store fills on what it returns and
  every record it appends as the optional `meta_hash` member, and a put
  condition on it, failing with a `ConflictError` whose `Meta` is set.
  The content hash says nothing about the metadata. filestore's cursor
  already kept this hash; Annex A's worked example now shows the member.
- Language-neutral fixtures, the conformance corpus RFC 0001 names:
  `testdata/render/<case>.input.json`, everything a render fixture is a
  function of, beside its block, parts and manifest;
  `testdata/lostupdates/*.json`, journals with damaged lines and what a
  reader reports from each cursor; and `testdata/manifest/*.json`,
  `agentmemory:render` records with the manifest in force after each,
  or the refusal, unresolved or malformed; `testdata/neutralise.json`,
  the heading rule's cases; `testdata/render/trust.json`, the trust each
  part carries; `testdata/search/reference.json`, the reference match
  with each option; and `testdata/hashes.json`, content and metadata
  hashes. Tests read every fixture back from the file alone;
  `go test . -update` writes them.
- `CheckScope` and `CheckRef`, which refuse a scope or a name that is
  not a name with `ErrInvalid`, for a store to call before a read.
- `EntryPart(e, bound)`, the part an entry renders as whether or not a
  render holds it, so a product records an omitted part's `size` as
  agentsession means it, the bytes the part would have added, rather
  than the content's size.

- `WithFixedNames(scope, names...)`: a scope whose entry names the
  product fixed, where `memory_save` refuses any other name and
  `memory_forget` refuses those, each error naming the fixed entries,
  and the writers' descriptions say so (#48).
- `WithInsert(scopes...)` adds `memory_insert` (`InsertTool`), which
  creates an entry under a name it gives, `InsertName(at, content, n)`:
  `YYYYMMDD-HHMMSS-<8 hex of the content hash>`, then `-2`, `-3` while
  the name is taken, each attempt a put with `IfHash("")`, so an insert
  never overwrites. The result and its `WriteRecord` name the entry
  (#48).
- Search options (#47): `SearchOptions{Any, Meta, UpdatedAfter,
  UpdatedBefore}`, the optional `Searcher` interface that names the
  options a store supports and searches with them, `SearchSupport`,
  and `SearchWith(ctx, s, …)`, which refuses an option the store does
  not support with `ErrUnsupported` rather than ignore it. The
  in-memory store, filestore and sqlite support all four; the first
  two through `SearchOptions.Filter`, ranking `any` by how many of the
  words an entry holds, sqlite with OR in FTS5 ranked by bm25.
  `memory_search` gains `any`, `meta`, `updated_after` and
  `updated_before` arguments for the options its store supports, and
  none for the others. `storetest` checks each option a store supports
  and that it refuses the others.
- `LastSeqer`, an optional store interface answering the journal's
  last sequence number without reading it, and `LastSeq(ctx, s)`,
  which falls back to reading the journal. The in-memory store,
  filestore and sqlite implement it, and `storetest` checks it (#49).
- `LostUpdate.Break` and `LostUpdate.AfterDamage`: a record whose
  `Replaced` is not the last state the window holds for its entry
  breaks the chain, and one after a record the journal could not read
  may be that damage (#46).

### Security

- **Breaking:** `filestore` follows no link. It opens every path through an
  `os.Root` on its directory, so nothing it opens resolves outside it,
  and checks each file and scope directory with `Lstat`, so a link
  inside it is not followed either. A committed `project/x.md` that
  points at `~/.ssh/id_ed25519` was read, rendered into the block and
  copied into the journal; it is now not an entry, and a write to its
  name replaces the link. A scope directory that is a link is refused
  with an error by every read, write, render and `Reconcile`, rather
  than read as empty, which would have tombstoned its entries; a
  journal or lock that is a link is refused; a cursor that is a link is
  rebuilt. A file with more than one hard link is treated as a link
  where the platform reports link counts, a non-regular file is refused
  after the open as well as before it, and files are opened without
  blocking, so a FIFO swapped in cannot hang a writer under the lock.
  Annex A names what the rule does not cover: the store's own
  directory, which is followed; a scope swapped for a link inside the
  root mid-read; Windows hard links. Annex A states it under
  *Links*.
- Memory content is untrusted input to the model, and the block says
  so. Every `Part` carries `Trust`, agentsession's trust form: the
  title, the scope headings and the summary read nothing, and an entry
  part and an omission line carry their scope's labels,
  `untrusted` unless the product sets them with `WithScopeTrust`.
  **Breaking:** `Part.Trust` is a pointer, so `==` between two parts
  now compares the pointers and is false for equal parts of two
  renders; compare `ID` and `Text`.
- **Breaking:** `memory_search` declares an `agenttool.Flow` whose
  `Reads` is `untrusted` unless the product sets it with
  `WithSearchReads`, so a harness labels its result in the session and
  a policy that decides by flow treats it as untrusted where it said
  nothing before.
- **Breaking:** filestore refuses links: an entry file that is a link
  or a hard link is not an entry, and a linked scope directory is an
  error (see Security below for the whole rule).
- `memory_patch` is conditional on the metadata it read as well as the
  content, so a patch no longer undoes another session's change to the
  entry's description made between its read and its write; on a
  conflict it reads again, as it does for content. `memory_save` that
  leaves `meta` out, keeping the metadata it read, is conditional on it
  too, and reads the metadata again on a conflict (RFC 0001 open
  question 1).
- `memory_save` of an entry its read did not find is based on the empty
  string and conditional on no metadata, so another session's create
  between the read and the put is a fork `LostUpdates` reports, and one
  with metadata is refused with `ErrConflict`; it was overwritten with
  nothing recorded.
- **Breaking (block bytes):** a heading of level one to three inside an
  entry's content is written at level four, a setext underline is
  escaped and a line that begins with `<` is escaped, on every line,
  inside code fences, block quotes and list items too, after any run of
  spaces, tabs, `>` and list markers, with a lone `\r` ending a line as
  CommonMark ends one; a description's line ends are spaces; and a code
  fence an entry leaves open has its opener escaped, so it cannot turn
  the parts after it into code or an HTML block. An entry cannot open a
  scope, an entry part or a summary of its own in the block. A block
  whose entries held such text renders differently; the `headings` and
  `forged` render fixtures and `testdata/neutralise.json` pin the rule.
  The model reads the neutralised text, so `memory_patch`'s description
  says to copy `old_text` holding a heading from `memory_search`.

### Changed

- **Breaking:** `LostUpdates` judges a record by its own `Prev` and
  `Replaced`: a fork is reported wherever it lies, from any cursor, so
  a fork right after the cursor is reported, which it was not (#49).
  It no longer stops at the first error the journal yields: it reads
  on, reports the lost updates on both sides, and returns every error
  joined (#46). A record that breaks the chain is reported too, where
  the window holds the entry's earlier record; `Over` is that record's
  state, or `Replaced` when the window holds none. Read from 0, the
  window holds every entry's start only when the journal's first record
  it can read is 1, or follows the damaged lines before it; a journal
  whose start was removed is read as from a cursor.
- **Breaking:** a read of a scope or a name that is not a name is
  refused with `ErrInvalid` by every store. `NewMemStore` listed
  nothing for one and answered `ErrNotFound`; filestore and sqlite
  already refused it. `storetest` pins it (RFC 0001 open question 2).
- `Manifest` marshals `entries` as `[]` when it has none, so
  `Manifest.Record` and `RecordSince` write `"entries":[]` for a
  manifest a product built from a nil list, as the one of a block
  dropped whole is, rather than `null` (RFC 0001 open question 6).
- `Match` counts a word the query gives twice once.
- memory_search's description and its `query` argument say a word must
  appear in an entry's name, metadata or content: every metadata value
  is searched, not only the description.
- Requires agenttool v0.0.28 and openresponses v0.0.18; the tools'
  integration test runs under agentturn v0.0.35.

## v0.0.10 - 2026-10-02

### Added

- `ManifestFold.Record(m)` returns the smallest record of a manifest
  over the manifests the fold holds: the whole, or the delta on
  whichever of the last `ManifestFoldDepth` manifests in force gives
  the smaller, a tie going to the one in force. A writer that has
  folded the session's path but kept no manifest of its own, as a kit
  taking a session up after a restart has, wrote `RecordSince` the
  manifest in force, the other agent's, and so the whole manifest at
  its first hand-back; the fold held its own last manifest all along
  (agentkit#68).
- `OmitBlock`, the omission reason for an entry left out because the
  product left the whole block out, as when its share of an
  instruction budget reached zero or `Render` refused the bound with
  `ErrBudget`. `Render` never writes it; a product records a manifest
  with every entry omitted under it for a turn the model saw no memory
  on, so a reader tells that turn apart from one whose store was empty
  without resting on an empty reason (agentkit#69).

### Fixed

- `filestore`: a journal whose last complete line was not a record, as
  two writes cut off in a row leave it, refused every later write with
  "journal's last record is not a change", for ever, since nothing
  repairs the journal. The next sequence number is now read from the
  last line that is a record, walking back past damaged lines as
  readers already did (#12).
- `filestore`: a journal line that decoded but carried no `seq`, such
  as `{}`, counted as record 0 and reset the cursor, so the next write
  took a number already used; one with a `seq` and no entry became a
  state for the name `/` that the next `Reconcile` tombstoned. A record
  has a positive `seq`, an entry with a scope and a name, and a hash; a
  line without them is damage, reported and skipped (#12).
- `filestore`: a write over a hand-written file the store cannot
  journal, empty or over the bound, recorded `replaced` as the hash of
  that file, which no record held, so `LostUpdates` reported the write
  as lost and a `Forget` kept content no record had. `replaced` is now
  the journal's last state for the name, and such a tombstone carries
  the journal's last record (#12).
- `filestore`: a waiting writer's back-off doubled past the 50 ms the
  documentation gives, to 64 ms; it now stops at 50 ms. A lock whose
  holder could not name its host is never taken over.
- `filestore`: the cursor's hash of the journal's first line was
  computed before a write that terminated a lone partial line, so the
  next write rebuilt the cursor once; it is computed after.

### Documentation

- `docs/filestore-format.md` specifies the file store's on-disk format
  for a program that reads or appends to the directory beside the
  reference store: the layout and names, the entry file and its
  frontmatter, the journal record's members and encoding, how `seq` is
  allocated and recovered, what `prev` and `replaced` chain and what a
  fork is, tombstones, reconciled changes, the torn-tail and damaged
  line rules, the order and durability of a write, the lock and its
  takeover, the cursor, and the rules a second writer follows.
  `filestore/format_test.go` reads the document's examples and holds
  the package to them (#12).

### Dependencies

- agenttool v0.0.14 to v0.0.15 and openresponses v0.0.12 to v0.0.14,
  in the root module and in `sqlite`, and agentturn v0.0.15 to
  v0.0.16, which the tools' integration test alone depends on. No API
  of this module changes with them.

## v0.0.9 - 2026-10-01

### Added

- `WithScopeMaxBytes(scope, n)` caps what one scope's entries, and the
  line naming its omissions, may take of the block, inside
  `WithMaxTotalBytes`. Every scope packed against the one bound in
  order, so a full scope starved the scopes after it: 20 environment
  entries under 3,575 bytes left no room for 2 user entries, and
  reordering moved the starvation onto the other scope. An entry a cap
  leaves out is `OmitBudget`; a cap under zero is refused with
  `ErrBudget`. Without it nothing changes (#38).
- `ManifestFold` folds a session's records under `ManifestNS` and
  resolves a delta whose base is any of the last `ManifestFoldDepth`
  (eight) distinct manifests in force, not only the current one. In a
  handoff between two agents with their own memories, the manifest in
  force at a hand-back is the other agent's, so `RecordSince` on it
  wrote the whole manifest every time: 84 KB per hand-back for 600
  entries. The agent's own last manifest is now a base a reader
  resolves, so a writer passes it to `RecordSince` when that delta is
  the smaller (#37).

### Changed

- The record format under `ManifestNS`: a delta may be based on any of
  the last `ManifestFoldDepth` distinct manifests in force.
  `ApplyManifestRecord` still resolves only the manifest in force and
  refuses such a delta with `ErrManifestBase`, so a writer records one
  only once the session's readers fold with `ManifestFold`.

### Dependencies

- agenttool v0.0.12 to v0.0.14, in the root module and in `sqlite`, and
  agentturn v0.0.13 to v0.0.15, which the tools' integration test alone
  depends on. No API of this module changes with them.

## v0.0.8 - 2026-10-01

### Breaking

- `Render` and `RenderParts` refuse a bound they cannot meet with the
  new `ErrBudget` and no block. `WithMaxTotalBytes(n)` with `n` under
  one meant the 32 KiB default, so a caller whose share of a budget
  came to zero or less, which is when there is no room, got the
  largest block the module renders; and a bound under what the title,
  the summary and one heading per scope take was exceeded without a
  word. Leaving the option out still means `DefaultMaxTotalBytes`
  (#17).

### Documentation

- `filestore.Reconcile`'s doc and the README say that it opens every
  entry file, so its cost grows with the number of entries, a few
  milliseconds at five hundred. The 44 µs v0.0.2 reported is the
  journal read from the cursor, not the call. Comparing modification
  times instead would miss an edit made in place, so the scan stays
  (#18).

### Dependencies

- agenttool v0.0.11 to v0.0.12, in the root module and in `sqlite`, and
  agentturn v0.0.12 to v0.0.13, which the tools' integration test alone
  depends on. No API of this module changes with them.

## v0.0.7 - 2026-09-29

### Added

- `Manifest.RecordSince(prev)` records a manifest as a delta on the
  last one the session recorded: `base` and `hash`, the two manifests'
  hashes, and `entries` and `omitted` with each run of entries that
  stayed in place and unchanged written `{"keep":n}` and the rest
  whole. `Manifest.Record` repeated every entry the block showed or
  left out, about 140 bytes each, on every write, so under 600 entries
  a 3 byte patch recorded 84 KB of manifest; its delta is one entry,
  about 350 bytes. It writes the whole record when that is no larger.
  `ApplyManifestRecord` folds a record of either form onto the manifest
  in force, and refuses a delta on another manifest with
  `ErrManifestBase`. The README's wiring records the delta after a
  session's first manifest (#33).
- `memory_search` claims `agenttool.ReplaySafe`, so a harness resuming
  a session runs again a search a crash cut off, where it answered it
  as possibly run with its output lost. The writers still claim
  nothing: a save run again records the session's own first run as a
  lost update, a patch run again fails or edits twice, and a forget run
  again removes what another session saved in between (#32).

### Dependencies

- agenttool v0.0.10 to v0.0.11, in the root module and in `sqlite`, and
  agentturn v0.0.11 to v0.0.12, which the tools' integration test alone
  depends on and which brings agentsession v0.0.15 to it. No API of this
  module changes with them.

## v0.0.6 - 2026-09-29

### Breaking

- **sqlite: the tables are renamed** `memory_entries`,
  `memory_journal` and `memory_entries_fts`, with the journal's index
  `memory_journal_entry`. agentsession's sqlite store also names its
  table `entries`, and both created theirs with `CREATE TABLE IF NOT
  EXISTS`, so on one shared file whichever opened second adopted the
  other's table: with sessions first the first `memory_save` failed with
  `no such column: content`, and with memory first the session store
  refused to open. The two now share a file. `Open` renames the tables
  of a database an earlier release wrote in its schema transaction,
  when all three have this store's columns and none of the new names
  exists; another program's `entries` is left alone. A release before
  this one that opens a migrated file creates empty unprefixed tables
  and does not see the renamed ones, so every process on a file moves
  together. Anything that queries the tables by name moves with them
  (#29).

### Added

- sqlite: `Open` fails, naming the table and its columns, when a table
  of one of the store's names has other columns, where before the
  mismatch surfaced as a column error at the first read or write.

### Dependencies

- agenttool v0.0.9 to v0.0.10, in the root module and in `sqlite`, and
  agentturn v0.0.10 to v0.0.11, which the tools' integration test alone
  depends on. No API of this module changes with them. modernc.org/sqlite
  stays at v1.59.0: v1.60 requires Go 1.26, above this module's floor.

## v0.0.5 - 2026-09-28

### Breaking

- **The rendered block changes.** The line with the counts and the
  budget, `Entries: … Block: n of m bytes (k free). Entry limit: …`,
  is the block's last line instead of its second, and the block no
  longer ends with a newline, so it is one byte shorter. The line
  changes on every write, and the block is the instructions, the prefix
  every provider's prompt cache keys on: with it first, a write
  invalidated the cached prefix at byte 83, before every entry, tool
  and item; now a write keeps every entry before the one it touched.
  Everything else in the block is byte for byte what it was, and
  `Manifest` does not change. Every golden that pins a rendered block,
  here or in a consumer, moves; a product that joined the block to
  what follows with a blank line still gets one. `Usage` says the
  budget is on the block's last line (#23).
- **`Render` is `RenderParts` joined.** `RenderParts(ctx, s, scopes,
  opts...)` returns the block as `[]Part`, `Part{ID, Text}`: the title
  (`memory`, `TitlePartID`), each scope heading (`memory/<scope>`), each
  entry (`memory/<scope>/<name>`, `PartID`), each scope's omission line
  (`memory/<scope>:omitted`) and the summary line (`memory:summary`,
  `SummaryPartID`), with the `Manifest`. `JoinParts` joins them with
  `PartSeparator`, one blank line, which is agentsession's
  `PartSeparator`; the type and the constant are this module's own,
  since it does not import the session format. A product recording its
  instructions as parts, through agentturn v0.0.10's
  `session.WithInstructionsParts`, hands agentsession these parts
  beside its own instead of parsing the block, and a write to one entry
  is recorded as that entry's part and the summary. An empty scope's
  `No entries.` is in its heading's part. A scope given twice, which
  would name its parts twice and which agentsession refuses, is now
  `ErrInvalid` from `Render` and `RenderParts` (#24; feeds agentturn
  #114 and agentkit).

### Added

- `WithRendered(func() Manifest)`: `memory_save` names the hash the
  rendered block showed for the entry as the write's base, rather than
  the hash of its own read. The model composed the content from the
  block, and a write another session made after the render is the one
  the save discards; with the option that save's `Prev` is the block's
  hash, so `LostUpdates` reports it, and the result line tells the model
  the entry changed after the render. An entry the block did not show,
  a create or one it omitted, is based on the save's own read as
  before. With the option set, the result line ends by saying which base
  the write took. `memory_patch` is unchanged; its edit is anchored in
  the stored text. A product sets the option to return the manifest of
  its last `Render` (#22).
- `WithReadScopes(scopes...)`: scopes the model may read and not write.
  They join `memory_search`'s `scopes` enum and are searched when a
  call names none, so an entry the block omitted from a scope the
  product renders but does not hand to `Tools` is reachable, as the
  block says. `memory_save`, `memory_patch` and `memory_forget` refuse
  them with `scope <name> is read-only`, which their descriptions state.
  `Tools` panics on a read scope that is not kebab-case, is given twice
  or is also writable, and now on a writable scope given twice (#26).
- The four tools carry `agenttool.Annotations`, each with a title:
  `memory_search` read-only, `memory_save` and `memory_forget`
  destructive, since a save replaces the entry whole, and
  `memory_patch` neither; none is open-world. The title keeps
  `memory_patch`'s annotations from being the zero value, which a host
  such as mcpserver serves as none, and MCP then defaults to destructive
  and open-world. The schema check the tools add is built on
  `agenttool.Wrap`, which forwards every property the tool declares,
  instead of an embedding that forwarded `Strict` and `Sequential` alone
  (#27).

### Changed

- `memory_search`'s description says every scope it reaches is searched
  when the call names none, where with more than one scope it said to
  name one on every call, which was the writers' rule; with one scope it
  says `scopes` may be left out. The argument has always been
  optional. The description, and so the tool's definition hash,
  changes.

### Fixed

- sqlite: `Open` on a database that does not exist yet no longer fails
  with `SQLITE_BUSY` when several processes open it at once. Each
  process's first connection switches the new file to WAL, and SQLite
  refuses that switch at once, without consulting the busy handler,
  while another process holds the file; `Open` now retries the schema
  transaction on `SQLITE_BUSY` with a short growing pause, for as long
  as the five second busy timeout would have waited. A new test opens
  a fresh path from four processes at the same instant, which the
  goroutine test could not reach (#25).

### Dependencies

- agenttool v0.0.8 to v0.0.9, in the root module and in `sqlite`, and
  agentturn v0.0.9 to v0.0.10, which the tools' integration test alone
  depends on.

## v0.0.4 - 2026-09-28

### Dependencies

- agenttool v0.0.7 to v0.0.8, in the root module and in `sqlite`, and
  agentturn v0.0.8 to v0.0.9, which the tools' integration test alone
  depends on. No API of this module changes with them.

## v0.0.3 - 2026-09-24

### Dependencies

- openresponses v0.0.9 to v0.0.12 and agenttool v0.0.5 to v0.0.7, in
  the root module and in `sqlite`, and agentturn v0.0.5 to v0.0.8,
  which the tools' integration test alone depends on. No API of this
  module changes with them.

## v0.0.2 - 2026-09-23

### Breaking

- `Store.Put` and `Store.Forget` return the journal record they
  appended, `(*Change, error)`, so a caller records a write without
  reading the journal back. A refused write returns nil. Every store,
  here or elsewhere, takes the new signature, and `storetest` checks
  that the record returned is the record the journal holds (#6).
- The four tools return an `agenttool.Result` rather than a string, so
  a write can carry that record; the text the model sees is unchanged.
  The module requires `agenttool` v0.0.5 for `Recordable` (#6).
- `Change.Prev` is now the hash the write was built on, not the hash the
  store held: the base the caller named with `IfHash` or the new
  `BasedOn`, or, when the caller named none, the stored hash, which is
  what it was before. The hash a change replaced moved to the new
  `Change.Replaced`, which is what records chain through, so a reader
  that walked `Prev` to chain the journal reads `Replaced` now (#1).
- `Render`'s `MaxTotalBytes` bounds the block, not the content of the
  entries it holds: the header, the scope headings, the per-entry
  headings with their descriptions and the list of what was left out
  are all counted, and the header reports the block's own size as
  `Block: n of m bytes (k free)` rather than the content total as
  `Used:`. The free count is written at the width of the bound, padded
  with spaces, so that the header's width depends on the size it
  reports and on nothing else and the size it states is the block's own
  length. A store of many short entries rendered several times its
  budget before; the same store now renders inside it and shows fewer
  entries (#3).
- `Render` skips an entry that does not fit and goes on to the next
  instead of omitting it and everything after it, so a large entry no
  longer hides the smaller ones that sort after it. Block order is
  still list order (#8).
- The scopes a product allows are in each tool's JSON Schema as an
  enum, not only in the description, and `scope` is a required argument
  when there is more than one: a call that omits it is now an error
  naming the choices rather than a write into the first scope listed,
  which under the README's own split is the widest. With one scope the
  argument may still be left out. A call is checked against that schema
  before it runs, so a missing required argument is an error the model
  can read rather than an empty string: a `memory_patch` without
  `new_text` used to delete `old_text` (#5).
- `memory_save` keeps the entry's metadata when the call leaves `meta`
  out, instead of deleting the description the rendered block, the
  index and `Search` use; `{}` clears it. The tool reads the entry
  first and anchors the write with `BasedOn`, so the result says what
  it replaced and what became of the metadata, and the journal shows a
  save that landed on another channel's write (#4).
- `filestore.Reconcile` reads the journal from a cursor kept beside it
  in `.state.json` rather than whole, so a product that reconciles
  before every render stops paying for the store's whole history on
  every turn: reading a 4,000 record journal took 9.6 ms and reading
  from the cursor takes 44 µs, whatever the journal holds, and a run
  with nothing to do writes nothing. The file is derived: a missing or
  damaged one, one whose offset is past the journal's end, and one
  written against another journal, which it tells by the hash of the
  journal's first line, are all rebuilt from the journal (#7).
- A write through `filestore` records a person's edit to the entry it
  is about to replace, as a change by nobody with
  `Source: "reconciled"`, so nothing a person wrote is lost when the
  agent writes before anything reconciles, and the journal no longer
  ends up with a `Prev` naming a hash no record holds. The record waits
  for the entry file, so a write that fails still writes nothing (#7).

### Added

- `Manifest.Hash`, `ManifestNS` (`agentmemory:render`) and
  `Manifest.Record`: the manifest has an identity, so a product records
  it when the render has moved rather than writing a byte-identical one
  every turn, and under a namespace a reader recognises without knowing
  the product. The README documents the pattern (#9, #10).
- `WriteRecord` and `WriteNS` (`agentmemory:write`): a memory write's
  result carries the journal record it produced as
  `agenttool.Result.Details`, which implements `agenttool.Recordable`,
  so a recorder writes it beside the call under a namespace a reader
  recognises and the model never sees it (#6).
- `Change.Source` and `SourceReconciled`: where a change the store did
  not write came from (#7).
- `ManifestEntry.Reason` on an omitted entry, with the `OmitBudget`
  constant, so a session can record why the model was not given an
  entry (#3, #8).
- `BasedOn(hash)`, a `PutOption` that records the hash a write was
  built on without making it a precondition, and
  `PutOptions.BaseFor(stored)` for a store to resolve it (#1).
- `LostUpdates(ctx, store, after)` and `LostUpdate`: the journal records
  whose `Prev` is not the state they replaced, which is a write composed
  from a state another writer had already replaced, or an entry changed
  outside the journal. `storetest` holds every store to it (#1).

### Fixed

- `filestore`: the takeover of a lock whose holder is dead is atomic.
  A writer now links the lock to a name derived from the dead holder's
  identity, which only one writer's link can create, and proves it
  linked the lock it inspected before removing it, so two writers that
  find one dead holder's lock no longer both take it over, both read
  the same next sequence number from the journal's tail and both append
  it. `BreakLock` also removes a claim a taker left behind. A file
  system that gives no links, or a directory this process may not
  write, comes back as `ErrLocked` naming the holder rather than as an
  error about a file the caller never asked for, and a writer releases
  only a lock it can prove is its own (#2).
- `sqlite`: `Open` sets the busy timeout before the pragma that takes a
  lock on the database and applies the schema inside the writer's
  immediate transaction, so two processes opening one database at once
  queue on the write lock instead of one of them failing with
  `SQLITE_BUSY`. The sequence number was already allocated inside the
  transaction that writes the record, and the column is the journal
  table's primary key, so sqlite never had filestore's race; a test
  now holds it to that (#2).

## v0.0.1 - 2026-09-20

- Initial release: `Scope`, `Entry`, `Change` and the `Store` contract
  with `IfHash`, a sequence-cursored `Journal` whose records chain
  through `Prev`, and session attribution through `WithSession`;
  `CheckEntry`, `Hash`, `Match` and the typed `SizeError` and
  `ConflictError`; `NewMemStore`; `Tools` returning `memory_save`,
  `memory_patch`, `memory_forget` and `memory_search` over the scopes a
  product allows; `Render` with `Manifest` and `Usage`; the `filestore`
  package with atomic writes, a holder-naming lock, per-scope indexes,
  a JSONL journal and `Reconcile`; the `sqlite` nested module with
  FTS5 search; and the `storetest` conformance suite.
