// Package filestore is the reference [agentmemory.Store]: one
// directory per scope, one Markdown file per entry with a frontmatter,
// an INDEX.md per scope listing every live entry, and one append-only
// journal.jsonl at the root. A person can open, edit, diff and commit
// the directory; git shows what the agent remembered and when.
//
//	memory/
//	  journal.jsonl
//	  .state.json
//	  user/
//	    INDEX.md
//	    style.md
//	  project/
//	    INDEX.md
//	    build.md
//
// journal.jsonl is the record; .state.json is the cursor beside it,
// how far the store has read the journal and the hashes it last knew,
// so a person's edit is noticed without reading the journal again. It
// is derived, and a missing or damaged one is rebuilt.
//
// Writes are atomic (write, fsync, rename) and serialised by one lock
// file at the root that names its holder, is taken over when its
// holder is dead, and is waited for only so long. Reads take no lock:
// a rename is atomic, so a reader sees an entry before or after a
// write, never torn.
//
// The directory is a format other programs may read and append to;
// docs/filestore-format.md specifies it, and format_test.go holds the
// code to that document's examples.
//
// The package imports agentmemory and the standard library only.
package filestore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ChristopherDavenport/agentmemory"
)

// Store is a directory-backed [agentmemory.Store]. Several handles on
// one directory, in one process or many, share the store; the lock
// serialises their writes.
type Store struct {
	dir         string
	max         int
	lockTimeout time.Duration
	now         func() time.Time

	// mu serialises this process's writers before the lock file does,
	// so two handles in one process do not spin on each other.
	mu sync.Mutex
	// queued is set while a wait for a turn stands, see waitTurn.
	queued atomic.Bool
}

// Option configures [Open].
type Option func(*Store)

// WithMaxEntryBytes sets the content bound; the default is
// [agentmemory.DefaultMaxEntryBytes].
func WithMaxEntryBytes(n int) Option {
	return func(s *Store) { s.max = n }
}

// WithLockTimeout sets how long a write waits for one live holder of the
// lock; the default is [DefaultLockTimeout]. While the lock passes from
// writer to writer the write waits on, for ten times that at most, and then
// fails with [ErrLocked] too. Writes through one Store wait for each other
// before that.
func WithLockTimeout(d time.Duration) Option {
	return func(s *Store) { s.lockTimeout = d }
}

// WithClock sets the clock that stamps Updated and At, for tests that
// want a fixed one.
func WithClock(now func() time.Time) Option {
	return func(s *Store) { s.now = now }
}

// Open opens the store at dir, creating the directory when it does not
// exist.
func Open(dir string, opts ...Option) (*Store, error) {
	s := &Store{
		dir:         dir,
		max:         agentmemory.DefaultMaxEntryBytes,
		lockTimeout: DefaultLockTimeout,
		now:         func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		opt(s)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("filestore: create %s: %w", dir, err)
	}
	return s, nil
}

// Dir returns the store's directory.
func (s *Store) Dir() string { return s.dir }

// MaxEntryBytes implements agentmemory.Store.
func (s *Store) MaxEntryBytes() int { return s.max }

// indexName is the per-scope index. Entries are kebab-case, so the
// uppercase name cannot collide with one.
const indexName = "INDEX.md"

func (s *Store) scopeDir(scope agentmemory.Scope) string {
	return filepath.Join(s.dir, string(scope))
}

func (s *Store) entryPath(scope agentmemory.Scope, name string) string {
	return filepath.Join(s.scopeDir(scope), name+".md")
}

// entryName is the entry file's name relative to the store's root.
func entryName(scope agentmemory.Scope, name string) string {
	return filepath.Join(string(scope), name+".md")
}

func (s *Store) journalPath() string { return filepath.Join(s.dir, journalName) }
func (s *Store) lockPath() string    { return filepath.Join(s.dir, lockName) }

// check refuses a scope or name that is not kebab-case before it is
// used as a path, so nothing outside the store is ever read.
func check(scope agentmemory.Scope, name string) error {
	if !agentmemory.ValidScope(scope) {
		return fmt.Errorf("%w: scope %q is not kebab-case", agentmemory.ErrInvalid, scope)
	}
	if !agentmemory.ValidName(name) {
		return fmt.Errorf("%w: name %q is not kebab-case", agentmemory.ErrInvalid, name)
	}
	return nil
}

// Get implements agentmemory.Store.
func (s *Store) Get(_ context.Context, scope agentmemory.Scope, name string) (*agentmemory.Entry, error) {
	if err := check(scope, name); err != nil {
		return nil, err
	}
	e, err := s.read(scope, name)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fmt.Errorf("%w: %s/%s", agentmemory.ErrNotFound, scope, name)
	}
	return e, nil
}

// read loads one entry file, or returns nil for none.
func (s *Store) read(scope agentmemory.Scope, name string) (*agentmemory.Entry, error) {
	r, err := s.root()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return readEntry(r, scope, name)
}

// readEntry loads one entry file through r, or returns nil for none. A
// scope directory that is a link holds no entries, and an entry file
// that is a link, or anything but a regular file, is not an entry:
// neither is followed.
func readEntry(r *os.Root, scope agentmemory.Scope, name string) (*agentmemory.Entry, error) {
	if ok, err := scopeIsDir(r, string(scope)); err != nil || !ok {
		return nil, err
	}
	data, info, err := readRegular(r, entryName(scope, name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular) {
			return nil, nil
		}
		return nil, fmt.Errorf("filestore: read %s: %w", entryName(scope, name), err)
	}
	d := decode(data)
	e := &agentmemory.Entry{
		Scope:    scope,
		Name:     name,
		Content:  d.content,
		Meta:     d.meta,
		Hash:     agentmemory.Hash(d.content),
		MetaHash: agentmemory.MetaHash(d.meta),
		Updated:  d.updated,
	}
	if e.Updated.IsZero() {
		// A file a person wrote by hand: the file's own time is the
		// best there is.
		e.Updated = info.ModTime().UTC()
	}
	return e, nil
}

// List implements agentmemory.Store. A file in the scope directory
// whose name is not kebab-case plus ".md" is not an entry and is not
// listed.
func (s *Store) List(_ context.Context, scope agentmemory.Scope) ([]agentmemory.Entry, error) {
	if !agentmemory.ValidScope(scope) {
		return nil, fmt.Errorf("%w: scope %q is not kebab-case", agentmemory.ErrInvalid, scope)
	}
	return s.list(scope)
}

func (s *Store) list(scope agentmemory.Scope) ([]agentmemory.Entry, error) {
	r, err := s.root()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if ok, err := scopeIsDir(r, string(scope)); err != nil || !ok {
		return nil, err
	}
	d, err := r.Open(string(scope))
	if err != nil {
		return nil, fmt.Errorf("filestore: list %s: %w", scope, err)
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, fmt.Errorf("filestore: list %s: %w", scope, err)
	}
	var out []agentmemory.Entry
	for _, de := range entries {
		name, ok := strings.CutSuffix(de.Name(), ".md")
		if !ok || !de.Type().IsRegular() || !agentmemory.ValidName(name) {
			continue
		}
		e, err := readEntry(r, scope, name)
		if err != nil {
			return nil, err
		}
		if e != nil {
			out = append(out, *e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Put implements agentmemory.Store: the entry file is written whole
// and renamed into place, the scope's index is rewritten, and the
// change is appended to the journal, all under the lock.
func (s *Store) Put(ctx context.Context, e agentmemory.Entry, opts ...agentmemory.PutOption) (*agentmemory.Change, error) {
	o := agentmemory.ResolvePutOptions(opts...)
	// Validate before taking the lock, so a bad entry never waits; the
	// size check is repeated under the lock with the stored size.
	if err := agentmemory.CheckEntry(e, 0, nil); err != nil {
		return nil, err
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	stored, err := s.read(e.Scope, e.Name)
	if err != nil {
		return nil, err
	}
	if err := agentmemory.CheckEntry(e, s.max, stored); err != nil {
		return nil, err
	}
	if err := o.Check(e.Scope, e.Name, stored); err != nil {
		return nil, err
	}
	now := s.now()
	e.Hash = agentmemory.Hash(e.Content)
	e.MetaHash = agentmemory.MetaHash(e.Meta)
	e.Updated = now
	e.Deleted = false
	if len(e.Meta) == 0 {
		e.Meta = nil
	}
	st, err := s.loadState()
	if err != nil {
		return nil, err
	}
	if err := s.writeAtomic(entryName(e.Scope, e.Name), encode(e)); err != nil {
		return nil, err
	}
	if err := s.reindex(e.Scope); err != nil {
		return nil, err
	}
	// A person's edit to this file that the journal has not seen goes
	// in before the record of the write that replaced it, so the chain
	// holds; both are written after the file, so a write that fails
	// leaves the journal as it was.
	if err := s.noteOutside(st, e.Scope, e.Name, stored, now); err != nil {
		return nil, err
	}
	// What the write replaced is the journal's last word for the entry,
	// which is the file's hash now that the file has been noted, unless
	// the file was one the store cannot journal, an empty or over-bound
	// one a person wrote; then it is the state before that, so the chain
	// never names a hash no record holds.
	held := st.held(e.Scope, e.Name)
	prev := o.BaseFor(held)
	if stored != nil && prev == stored.Hash && hashOf(held) != stored.Hash {
		// Anchored in the file the caller read, which the journal could
		// not take: as far as the journal can say, the write was built
		// on its last state, and a base no record holds would read as a
		// fork in LostUpdates.
		prev = hashOf(held)
	}
	c, err := s.appendChange(st, agentmemory.Change{
		Entry:    e,
		Prev:     prev,
		Replaced: hashOf(held),
		Session:  agentmemory.SessionFrom(ctx),
		Batch:    agentmemory.BatchFrom(ctx),
		At:       now,
	})
	if err != nil {
		return nil, err
	}
	if err := s.saveState(st); err != nil {
		return nil, err
	}
	return c, nil
}

// noteOutside appends the record of a state the store finds in place
// of the one it wrote, when there is one, and advances the cursor. The
// caller holds the lock.
func (s *Store) noteOutside(st *journalState, scope agentmemory.Scope, name string, cur *agentmemory.Entry, at time.Time) error {
	c, err := s.outside(st, scope, name, cur, at)
	if err != nil || c == nil {
		return err
	}
	_, err = s.appendChange(st, *c)
	return err
}

// Forget implements agentmemory.Store: the file is removed, the index
// rewritten, and a tombstone with the last content appended to the
// journal. [agentmemory.IfHash] and [agentmemory.IfMetaHash] are
// checked against the file under the lock, as Put checks them.
func (s *Store) Forget(ctx context.Context, scope agentmemory.Scope, name string, opts ...agentmemory.PutOption) (*agentmemory.Change, error) {
	if err := check(scope, name); err != nil {
		return nil, err
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	stored, err := s.read(scope, name)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, fmt.Errorf("%w: %s/%s", agentmemory.ErrNotFound, scope, name)
	}
	if err := agentmemory.ResolvePutOptions(opts...).Check(scope, name, stored); err != nil {
		return nil, err
	}
	now := s.now()
	st, err := s.loadState()
	if err != nil {
		return nil, err
	}
	if err := s.remove(entryName(scope, name)); err != nil {
		return nil, fmt.Errorf("filestore: remove %s/%s: %w", scope, name, err)
	}
	if err := s.reindex(scope); err != nil {
		return nil, err
	}
	if err := s.noteOutside(st, scope, name, stored, now); err != nil {
		return nil, err
	}
	// The tombstone is the entry's last record with Deleted set. That is
	// the file, once noted; for a file the store could not journal it is
	// the journal's last record for the name, when there is one, so the
	// content a tombstone keeps is content a record held.
	e := *stored
	held := st.held(scope, name)
	if known, ok := st.Entries[key(scope, name)]; !ok || !known.agrees(*stored) {
		if last, err := s.lastRecordFor(scope, name); err != nil {
			return nil, err
		} else if last != nil && !last.Entry.Deleted {
			e = last.Entry
		}
	}
	e.Deleted = true
	e.Updated = now
	e.MetaHash = agentmemory.MetaHash(e.Meta)
	c, err := s.appendChange(st, agentmemory.Change{
		Entry:    e,
		Prev:     hashOf(held),
		Replaced: hashOf(held),
		Session:  agentmemory.SessionFrom(ctx),
		Batch:    agentmemory.BatchFrom(ctx),
		At:       now,
	})
	if err != nil {
		return nil, err
	}
	if err := s.saveState(st); err != nil {
		return nil, err
	}
	return c, nil
}

// Search implements agentmemory.Store with [agentmemory.Match],
// listing by scope order then name.
func (s *Store) Search(ctx context.Context, scopes []agentmemory.Scope, query string, limit int) ([]agentmemory.Entry, error) {
	return s.SearchWith(ctx, scopes, query, limit, agentmemory.SearchOptions{})
}

// SearchOptions implements [agentmemory.Searcher]: every option.
func (s *Store) SearchOptions() []string { return agentmemory.AllSearchOptions() }

// SearchWith implements [agentmemory.Searcher] with
// [agentmemory.SearchOptions.Filter] over the scopes in order.
func (s *Store) SearchWith(ctx context.Context, scopes []agentmemory.Scope, query string, limit int, opts agentmemory.SearchOptions) ([]agentmemory.Entry, error) {
	for _, scope := range scopes {
		if err := agentmemory.CheckScope(scope); err != nil {
			return nil, err
		}
	}
	if err := opts.Check(s.SearchOptions()); err != nil {
		return nil, err
	}
	var all []agentmemory.Entry
	for _, scope := range scopes {
		es, err := s.List(ctx, scope)
		if err != nil {
			return nil, err
		}
		all = append(all, es...)
	}
	return opts.Filter(all, query, limit), nil
}

// Journal implements agentmemory.Store. A line that is not a record
// is yielded as an error and reading continues, so one damaged line
// does not hide the records after it.
func (s *Store) Journal(_ context.Context, after uint64) iter.Seq2[agentmemory.Change, error] {
	return func(yield func(agentmemory.Change, error) bool) {
		s.readJournal(after, yield)
	}
}

// LastSeq implements [agentmemory.LastSeqer]: the seq of the journal's
// last line that is a record, read from the file's tail without the
// lock, walking back past a torn or damaged tail as a write does.
func (s *Store) LastSeq(context.Context) (uint64, error) { return s.lastSeq() }

// Reconcile journals what changed outside the store: a person's edit
// to an entry file, a file they added, a file they removed. It reads
// the journal from the cursor it keeps beside it rather than whole, so
// what it costs follows what has happened since it last ran and not
// the store's whole history, compares every entry file with the
// journal's last state for that name, appends a change by nobody,
// Session empty and Source [agentmemory.SourceReconciled], for each
// difference, and rewrites the indexes. It returns the changes it
// recorded. A product that lets people edit the directory runs it
// before it renders.
//
// The cursor bounds the journal read, not the call: Reconcile still
// opens every entry file, since a file edited in place need not move
// its directory's modification time and a time and size can miss an
// edit within the clock's resolution, so its cost grows with the
// number of entries, a few milliseconds at five hundred.
//
// It is not the only thing that closes the gap. A write through this
// store records the person's version of the entry it is about to
// replace, because once the agent has written, the file and the
// journal agree again and no later Reconcile can tell that anything
// was there. Reconcile is what notices the entries the agent did not
// touch.
func (s *Store) Reconcile(ctx context.Context) ([]agentmemory.Change, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	st, err := s.loadState()
	if err != nil {
		return nil, err
	}
	was := *st
	scopes, err := s.scopes()
	if err != nil {
		return nil, err
	}
	live := map[string]agentmemory.Entry{}
	for _, scope := range scopes {
		es, err := s.list(scope)
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			live[key(e.Scope, e.Name)] = e
		}
	}
	// Every difference, in a fixed order so two runs agree.
	keys := make([]string, 0, len(live)+len(st.Entries))
	for k := range live {
		keys = append(keys, k)
	}
	for k := range st.Entries {
		if _, ok := live[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	now := s.now()
	var changes []agentmemory.Change
	touched := map[agentmemory.Scope]bool{}
	for _, k := range keys {
		scope, name, _ := strings.Cut(k, "/")
		var cur *agentmemory.Entry
		if e, ok := live[k]; ok {
			cur = &e
		}
		c, err := s.outside(st, agentmemory.Scope(scope), name, cur, now)
		if err != nil {
			return changes, err
		}
		if c == nil {
			continue
		}
		rec, err := s.appendChange(st, *c)
		if err != nil {
			return changes, err
		}
		changes = append(changes, *rec)
		touched[rec.Entry.Scope] = true
	}
	// A run that found nothing and had nothing to catch up on leaves
	// the cursor as it is, so the common call, before every render,
	// writes nothing at all. A cursor that had to be rebuilt is
	// written whatever it found, or the next run rebuilds it again.
	if !st.read || st.Seq != was.Seq || st.Off != was.Off {
		if err := s.saveState(st); err != nil {
			return changes, err
		}
	}
	for scope := range touched {
		if err := s.reindex(scope); err != nil {
			return changes, err
		}
	}
	return changes, nil
}

// scopes lists the scope directories, and refuses a link to one.
func (s *Store) scopes() ([]agentmemory.Scope, error) {
	r, err := s.root()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	d, err := r.Open(".")
	if err != nil {
		return nil, fmt.Errorf("filestore: list scopes: %w", err)
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, fmt.Errorf("filestore: list scopes: %w", err)
	}
	var out []agentmemory.Scope
	for _, de := range entries {
		switch {
		case !agentmemory.ValidName(de.Name()):
		case de.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
			return nil, linkedScope(de.Name())
		case de.IsDir():
			out = append(out, agentmemory.Scope(de.Name()))
		}
	}
	return out, nil
}

// remove removes name in the store's root; a link is removed, never
// followed.
func (s *Store) remove(name string) error {
	r, err := s.root()
	if err != nil {
		return err
	}
	defer r.Close()
	return r.Remove(name)
}

// modTime returns the modification time of name in the store's root,
// without following a link, and false when there is none.
func (s *Store) modTime(name string) (time.Time, bool) {
	r, err := s.root()
	if err != nil {
		return time.Time{}, false
	}
	defer r.Close()
	info, err := r.Lstat(name)
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime().UTC(), true
}

func key(scope agentmemory.Scope, name string) string { return string(scope) + "/" + name }

// hashOf returns e's hash, or "" for nil.
func hashOf(e *agentmemory.Entry) string {
	if e == nil {
		return ""
	}
	return e.Hash
}

// reindex rewrites a scope's INDEX.md: one line per live entry with
// its description, for the person reading the directory. The caller
// holds the lock.
func (s *Store) reindex(scope agentmemory.Scope) error {
	es, err := s.list(scope)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", scope)
	if len(es) == 0 {
		b.WriteString("No entries.\n")
	}
	for _, e := range es {
		fmt.Fprintf(&b, "- [%s](%s.md)", e.Name, e.Name)
		if d := e.Description(); d != "" {
			b.WriteString(" — ")
			b.WriteString(d)
		}
		b.WriteByte('\n')
	}
	return s.writeAtomic(filepath.Join(string(scope), indexName), []byte(b.String()))
}

var (
	_ agentmemory.Store     = (*Store)(nil)
	_ agentmemory.LastSeqer = (*Store)(nil)
	_ agentmemory.Searcher  = (*Store)(nil)
)
