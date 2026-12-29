// Package agentmemory is memory for Go agents over Open Responses: what
// the agent keeps between sessions about the user, the project and its
// own past work, in a scoped store with an append-only journal, changed
// only through tools and rendered into the instructions with a manifest
// for the session's provenance.
//
// An [Entry] is one remembered thing: a kebab-case name unique within a
// [Scope], Markdown content bounded by the store's limit, and metadata
// such as a description. A [Store] holds entries and a journal of every
// change; [NewMemStore] is the in-memory one, filestore the reference
// one a person can open, edit and commit, and sqlite the one with
// full-text search. [Tools] returns the four tools through which the
// model reaches a store, so every write is a function call in the
// transcript. [Render] turns the entries of the scopes a product names
// into the block it puts in agentturn's Config.Instructions, bounded in
// total, and the [Manifest] of what the block held.
//
// The package depends on openresponses, agenttool and the standard
// library. The agent loop is never imported; a product wires the block
// and the tools into its configuration.
package agentmemory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Scope says whose memory an entry is. Products define the values;
// "user", "project" and "session" are the conventional three. A scope
// has the same grammar as a name: see [ValidName].
type Scope string

// Entry is one remembered thing.
type Entry struct {
	Scope Scope `json:"scope"`
	// Name is kebab-case and unique within the scope.
	Name string `json:"name"`
	// Content is Markdown, bounded by the store's limit.
	Content string `json:"content"`
	// Meta is what the product and the model add beside the content:
	// the description the index and the block show, a type, anything
	// else. Keys are kebab-case; values are one line each.
	Meta map[string]string `json:"meta,omitempty"`
	// Hash is "sha256:" and the hex digest of Content. A store sets it.
	Hash string `json:"hash"`
	// MetaHash is [MetaHash] of Meta, "" for none. A store sets it on
	// every entry it returns and every record it appends; a record
	// written before it existed has none, and a reader computes it from
	// Meta. [IfMetaHash] makes a write conditional on it.
	MetaHash string `json:"meta_hash,omitempty"`
	// Updated is when the store last wrote the entry. A store sets it.
	Updated time.Time `json:"updated"`
	// Deleted marks a tombstone in the journal; Content is then the
	// last content the entry held. A store never returns one from Get
	// or List.
	Deleted bool `json:"deleted,omitempty"`
}

// MetaDescription is the meta key the index and the rendered block
// show beside an entry.
const MetaDescription = "description"

// Description returns the entry's description, or "".
func (e Entry) Description() string { return e.Meta[MetaDescription] }

// Size returns the content's size in bytes, the number the bound
// applies to.
func (e Entry) Size() int { return len(e.Content) }

// Change is one journal record: the entry as it was after the change,
// what it replaced, and who made it.
type Change struct {
	// Seq is the record's position in the store's journal, monotonic
	// within one store and the cursor [Store.Journal] takes. It
	// promises nothing across stores.
	Seq uint64 `json:"seq"`
	// Entry is the entry after the change; a tombstone carries the
	// last content with Deleted set.
	Entry Entry `json:"entry"`
	// Prev is the hash of the content the write was built on: the one
	// the caller anchored it to with [IfHash] or [BasedOn], or, when it
	// anchored the write to nothing, the hash the store held. "" for a
	// create, and for a write built on an entry that did not exist.
	//
	// It is the writer's claim about what it was editing, which is what
	// makes a fork visible: two records with one Prev and different
	// hashes are two writes built on one read, and the later of them
	// lost the earlier. Chaining is Replaced's job.
	Prev string `json:"prev,omitempty"`
	// Replaced is the hash of the content the store held when the
	// change landed, "" for a create. Records chain through it: the
	// Replaced of each names the Entry.Hash of the record before it for
	// that entry, or is "" when there is none or that record is a
	// tombstone, and a record whose Prev is not its Replaced is a write
	// built on something else. See [LostUpdates].
	Replaced string `json:"replaced,omitempty"`
	// Session is the session that wrote the change, from
	// [WithSession], or "" for a person or an unattributed caller.
	Session string `json:"session,omitempty"`
	// Batch names the piece of work the change was one write of, from
	// [WithBatch], "" for a write that stands alone. [Undo] takes a batch
	// back.
	Batch string `json:"batch,omitempty"`
	// Source says where a change the store did not write came from,
	// "" for a write through the store. [SourceReconciled] is a state
	// the store found rather than wrote, such as a person's edit to a
	// file, which a store records so that nothing it overwrites is
	// lost.
	Source string `json:"source,omitempty"`
	// At is when the change was made, for display and the record. It
	// never orders records; Seq does.
	At time.Time `json:"at"`
}

// Sources a change can have beside a write through the store, carried
// on [Change.Source].
const (
	// SourceReconciled is a state the store found in place of the one
	// it last wrote: a person edited, added or removed an entry outside
	// the store, and the store recorded what it found before writing
	// over it. Session is empty on such a record, since nobody in a
	// session made it.
	SourceReconciled = "reconciled"
)

// Store holds entries and the journal of every change to them. Every
// implementation passes storetest.
type Store interface {
	// Get returns one live entry, or [ErrNotFound]. A scope or name
	// that is not a name is refused with [ErrInvalid], as it is by
	// List, Forget and Search: see [CheckRef].
	//
	// A read does not validate what it returns against [CheckEntry]: a
	// store whose entries can change outside it, as filestore's files
	// can under a person's editor, returns an entry as it finds it,
	// empty or over the bound, and its Hash is the hash of the content
	// returned.
	Get(ctx context.Context, scope Scope, name string) (*Entry, error)
	// List returns the live entries of a scope by name. A valid scope
	// the store has never seen lists nothing; one that is not a name is
	// [ErrInvalid].
	List(ctx context.Context, scope Scope) ([]Entry, error)
	// Put creates or replaces the whole entry, content and meta, and
	// appends the new state to the journal. It refuses an invalid
	// entry with [ErrInvalid], content over [Store.MaxEntryBytes] with
	// [ErrTooLarge], and, under [IfHash], a stored hash other than the
	// one expected with [ErrConflict]. Hash and Updated on e are
	// ignored and set by the store.
	//
	// It returns the record it appended, the caller's own copy, so a
	// write can be recorded beside the call that made it without
	// reading the journal back. A failed Put returns nil and writes
	// nothing.
	Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error)
	// Forget writes a tombstone: the entry leaves Get and List, and
	// the journal keeps its last content, and returns that record. A
	// missing entry is [ErrNotFound], whatever the options.
	//
	// Under [IfHash] or [IfMetaHash] the forget is conditional, as a Put
	// is: a live entry whose hash or metadata hash is not the one given
	// fails with [ErrConflict], a [ConflictError], and nothing is
	// written; the check and the tombstone are one step with respect to
	// other writers. A caller that read the entry and decided to forget
	// it names the hash it read, so a save landing in between is not
	// forgotten unseen. [BasedOn] does nothing here: a tombstone's
	// [Change.Prev] is the hash it removed.
	Forget(ctx context.Context, scope Scope, name string, opts ...PutOption) (*Change, error)
	// Search returns the live entries of the scopes that match query,
	// at most limit of them when limit is positive. What matches and
	// in what order is the store's: the in-memory store and filestore
	// use [Match] and list in the order the scopes were given, then by
	// name; sqlite matches each word as a token prefix and ranks by
	// full-text relevance, then by scope and name. A scope that is not
	// a name is [ErrInvalid].
	Search(ctx context.Context, scopes []Scope, query string, limit int) ([]Entry, error)
	// Journal yields every change with Seq greater than after, in
	// order; 0 reads from the beginning. A reader that stops early may
	// resume with the last Seq it saw. A record the store holds and
	// cannot read is yielded as an error in its place, with a zero
	// Change, and the records after it still follow: a reader must not
	// take the error for the journal's end. See [LostUpdates].
	Journal(ctx context.Context, after uint64) iter.Seq2[Change, error]
	// MaxEntryBytes is the content size Put refuses to exceed.
	MaxEntryBytes() int
}

// DefaultMaxEntryBytes is the per-entry bound every store starts with.
const DefaultMaxEntryBytes = 4 << 10

// PutOption configures one Put.
type PutOption func(*PutOptions)

// PutOptions is the resolved form of a Put's options, for a Store to
// read through [ResolvePutOptions].
type PutOptions struct {
	// IfHash is the hash the stored entry must have when Conditional
	// is set, "" meaning the entry must not exist.
	IfHash      string
	Conditional bool
	// Base is the hash the write was built on when the caller named one
	// through [BasedOn] and HasBase says it did. [IfHash] names one
	// too, and enforces it.
	Base    string
	HasBase bool
	// IfMetaHash is the metadata hash the stored entry must have when
	// MetaConditional is set, "" meaning none or no entry.
	IfMetaHash      string
	MetaConditional bool
}

// IfHash makes the Put conditional: it fails with [ErrConflict] when
// the stored content hash is not h, so a write built on a stale read
// fails instead of clobbering. "" means the entry must not exist.
func IfHash(h string) PutOption {
	return func(o *PutOptions) {
		o.IfHash = h
		o.Conditional = true
	}
}

// BasedOn records the hash the write was built on without making it a
// precondition: the Put still lands on whatever the store holds, and
// the journal record's Prev is h, so a later reader can see that two
// writes were built on one read and that the second lost the first.
// A caller that wants the write refused instead uses [IfHash], which
// records the same base.
//
// It is for a writer that reads, composes and writes whole, as
// memory_save does: an unanchored write leaves nothing to tell a lost
// update from an ordinary edit, because a store fills Prev from its own
// value when the caller claims none.
func BasedOn(h string) PutOption {
	return func(o *PutOptions) {
		o.Base = h
		o.HasBase = true
	}
}

// IfMetaHash makes the Put conditional on the metadata: it fails with
// [ErrConflict], a [ConflictError] with Meta set, unless the live
// entry's [MetaHash] is h, where a missing entry's is "". The content
// hash says nothing about the metadata, so a write that keeps the
// metadata it read, as memory_patch does, names it here, or it undoes a
// description another session changed in between. It does not change
// the record's Prev.
func IfMetaHash(h string) PutOption {
	return func(o *PutOptions) {
		o.IfMetaHash = h
		o.MetaConditional = true
	}
}

// MetaHash returns the hash of an entry's metadata, the form
// [Entry.MetaHash] carries: [Hash] of one line per key, in byte order of
// the keys, each the key, "=", the value and a line feed; "" for no
// metadata. A key is a name and a value one line, so the form is
// unambiguous.
func MetaHash(meta map[string]string) string {
	if len(meta) == 0 {
		return ""
	}
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(meta[k])
		b.WriteByte('\n')
	}
	return Hash(b.String())
}

// ResolvePutOptions applies the options to a zero PutOptions.
func ResolvePutOptions(opts ...PutOption) PutOptions {
	var o PutOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// BaseFor returns the hash a store records as the write's [Change.Prev]:
// the base the caller named through [IfHash] or [BasedOn], or the hash
// of the entry the store holds when it named none, "" for a create. A
// store calls it under its write lock, with the live entry or nil.
func (o PutOptions) BaseFor(stored *Entry) string {
	switch {
	case o.Conditional:
		return o.IfHash
	case o.HasBase:
		return o.Base
	case stored != nil:
		return stored.Hash
	}
	return ""
}

// Check reports an [ErrConflict] when the options are conditional and
// stored, the live entry or nil for none, does not satisfy them. A
// store calls it under its write lock, after reading the entry.
//
// The metadata condition is checked after the content's, against
// [MetaHash] of stored's Meta.
func (o PutOptions) Check(scope Scope, name string, stored *Entry) error {
	if o.Conditional {
		have := ""
		if stored != nil {
			have = stored.Hash
		}
		if have != o.IfHash {
			return &ConflictError{Scope: scope, Name: name, Want: o.IfHash, Have: have}
		}
	}
	if o.MetaConditional {
		have := ""
		if stored != nil {
			have = MetaHash(stored.Meta)
		}
		if have != o.IfMetaHash {
			return &ConflictError{Scope: scope, Name: name, Want: o.IfMetaHash, Have: have, Meta: true}
		}
	}
	return nil
}

// Errors a Store returns, each wrapped with the detail of the case.
var (
	// ErrNotFound is returned for an entry that is not live.
	ErrNotFound = errors.New("agentmemory: no such entry")
	// ErrInvalid is returned for a scope, name, content or meta that
	// breaks the rules in [CheckEntry].
	ErrInvalid = errors.New("agentmemory: invalid entry")
	// ErrTooLarge is returned for content over the store's bound; the
	// error is a [SizeError].
	ErrTooLarge = errors.New("agentmemory: entry over the size limit")
	// ErrConflict is returned by a conditional Put whose precondition
	// fails; the error is a [ConflictError].
	ErrConflict = errors.New("agentmemory: stored entry differs from the one expected")
)

// SizeError is the [ErrTooLarge] a Put returns, with the numbers the
// model needs to trim: the attempted size, the limit, and what the
// entry holds now.
type SizeError struct {
	Scope Scope
	Name  string
	// Size is the attempted content size and Limit the bound.
	Size, Limit int
	// Stored is the size the live entry holds, or -1 when there is
	// none.
	Stored int
}

func (e *SizeError) Error() string {
	msg := fmt.Sprintf("agentmemory: entry %s/%s is %d bytes, over the %d byte limit", e.Scope, e.Name, e.Size, e.Limit)
	if e.Stored >= 0 {
		msg += fmt.Sprintf("; it holds %d bytes now", e.Stored)
	}
	return msg + "; split it or trim it"
}

// Is reports [ErrTooLarge].
func (e *SizeError) Is(target error) bool { return target == ErrTooLarge }

// ConflictError is the [ErrConflict] a conditional Put returns: the
// hash the caller expected and the one the store holds, "" for no
// entry on either side.
type ConflictError struct {
	Scope      Scope
	Name       string
	Want, Have string
	// Meta says the condition that failed is [IfMetaHash]'s, and Want
	// and Have are metadata hashes.
	Meta bool
}

func (e *ConflictError) Error() string {
	if e.Meta {
		return fmt.Sprintf("agentmemory: entry %s/%s metadata has hash %s, not %s; read it again", e.Scope, e.Name, orNone(e.Have), orNone(e.Want))
	}
	switch {
	case e.Want == "":
		return fmt.Sprintf("agentmemory: entry %s/%s already exists with hash %s", e.Scope, e.Name, e.Have)
	case e.Have == "":
		return fmt.Sprintf("agentmemory: entry %s/%s no longer exists; expected hash %s", e.Scope, e.Name, e.Want)
	}
	return fmt.Sprintf("agentmemory: entry %s/%s has hash %s, not %s; read it again", e.Scope, e.Name, e.Have, e.Want)
}

// Is reports [ErrConflict].
func (e *ConflictError) Is(target error) bool { return target == ErrConflict }

func orNone(h string) string {
	if h == "" {
		return "none"
	}
	return h
}

// Hash returns "sha256:" and the hex digest of content, the form
// [Entry.Hash] and [Change.Prev] carry.
func Hash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Limits on names and metadata that every store enforces.
const (
	// MaxNameBytes bounds a scope or a name.
	MaxNameBytes = 64
	// MaxMetaBytes bounds the meta of one entry, keys and values
	// together, separately from the content bound.
	MaxMetaBytes = 1 << 10
)

// ValidName reports whether s is kebab-case: lowercase ASCII letters
// and digits in groups joined by single hyphens, between 1 and
// [MaxNameBytes] bytes. Scopes, names and meta keys all follow it, so
// a name is a file name, a directory name and a frontmatter key
// without escaping.
func ValidName(s string) bool {
	if s == "" || len(s) > MaxNameBytes {
		return false
	}
	prev := byte('-')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && prev != '-':
		default:
			return false
		}
		prev = c
	}
	return prev != '-'
}

// ValidScope reports whether s is a well-formed scope: see [ValidName].
func ValidScope(s Scope) bool { return ValidName(string(s)) }

// CheckScope refuses a scope that is not a name with [ErrInvalid]. A
// store calls it before it uses the scope in a read, so a scope that is
// not a name reaches nothing and every store answers it alike.
func CheckScope(scope Scope) error {
	if !ValidScope(scope) {
		return fmt.Errorf("%w: scope %q is not kebab-case (lowercase letters, digits and single hyphens, up to %d bytes)", ErrInvalid, scope, MaxNameBytes)
	}
	return nil
}

// CheckRef refuses a scope or a name that is not a name with
// [ErrInvalid]: see [CheckScope].
func CheckRef(scope Scope, name string) error {
	if err := CheckScope(scope); err != nil {
		return err
	}
	if !ValidName(name) {
		return fmt.Errorf("%w: name %q is not kebab-case (lowercase letters, digits and single hyphens, up to %d bytes)", ErrInvalid, name, MaxNameBytes)
	}
	return nil
}

// reservedMetaKeys are the frontmatter fields the file store writes
// itself, so meta may not use them.
var reservedMetaKeys = map[string]bool{"name": true, "updated": true}

// CheckEntry reports what a store refuses: an invalid scope or name,
// empty content or content that is not UTF-8, a meta key that is not a
// name or is reserved ("name", "updated"), a meta value with a line
// break or surrounding space, meta over [MaxMetaBytes] together, each
// as [ErrInvalid]; and
// content over limit as a [SizeError], with stored's size when the
// entry exists. Every store calls it in Put, so the rules are the
// same everywhere.
func CheckEntry(e Entry, limit int, stored *Entry) error {
	if !ValidScope(e.Scope) {
		return fmt.Errorf("%w: scope %q is not kebab-case (lowercase letters, digits and single hyphens, up to %d bytes)", ErrInvalid, e.Scope, MaxNameBytes)
	}
	if !ValidName(e.Name) {
		return fmt.Errorf("%w: name %q is not kebab-case (lowercase letters, digits and single hyphens, up to %d bytes)", ErrInvalid, e.Name, MaxNameBytes)
	}
	if e.Content == "" {
		return fmt.Errorf("%w: %s/%s has no content; use forget to remove an entry", ErrInvalid, e.Scope, e.Name)
	}
	if !utf8.ValidString(e.Content) {
		return fmt.Errorf("%w: %s/%s content is not valid UTF-8", ErrInvalid, e.Scope, e.Name)
	}
	metaBytes := 0
	for k, v := range e.Meta {
		if !ValidName(k) {
			return fmt.Errorf("%w: %s/%s meta key %q is not kebab-case", ErrInvalid, e.Scope, e.Name, k)
		}
		if reservedMetaKeys[k] {
			return fmt.Errorf("%w: %s/%s meta key %q is reserved", ErrInvalid, e.Scope, e.Name, k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%w: %s/%s meta %q spans lines; a value is one line", ErrInvalid, e.Scope, e.Name, k)
		}
		if strings.TrimSpace(v) != v {
			return fmt.Errorf("%w: %s/%s meta %q has leading or trailing space", ErrInvalid, e.Scope, e.Name, k)
		}
		if !utf8.ValidString(v) {
			return fmt.Errorf("%w: %s/%s meta %q is not valid UTF-8", ErrInvalid, e.Scope, e.Name, k)
		}
		metaBytes += len(k) + len(v)
	}
	if metaBytes > MaxMetaBytes {
		return fmt.Errorf("%w: %s/%s meta is %d bytes, over the %d byte limit", ErrInvalid, e.Scope, e.Name, metaBytes, MaxMetaBytes)
	}
	if limit > 0 && len(e.Content) > limit {
		se := &SizeError{Scope: e.Scope, Name: e.Name, Size: len(e.Content), Limit: limit, Stored: -1}
		if stored != nil {
			se.Stored = stored.Size()
		}
		return se
	}
	return nil
}

// Match reports whether e matches query as the reference stores
// search: every whitespace-separated word of query appears, ignoring
// case, in the entry's name, one of its meta values or its content.
// An empty query matches every entry.
func Match(e Entry, query string) bool {
	words := queryWords(query)
	return matchCount(e, words) == len(words)
}

type sessionKey struct{}

// WithSession attaches the session ID that writes through ctx, so a
// store records it on each change. One store serves many sessions at
// once, so the attribution travels on the context rather than the
// store; a product sets it on the context it runs the agent with.
func WithSession(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionKey{}, id)
}

// SessionFrom returns the session ID attached to ctx, or "".
func SessionFrom(ctx context.Context) string {
	id, _ := ctx.Value(sessionKey{}).(string)
	return id
}

type batchKey struct{}

// WithBatch attaches the name of the batch the writes through ctx belong
// to, so a store records it on each change, beside the session: the writes
// of one background pass, or of one import, which [Undo] takes back
// together. The writer chooses the name, and one that is never used twice;
// names that share a prefix ending in "/" are batches of one kind.
func WithBatch(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, batchKey{}, id)
}

// BatchFrom returns the batch attached to ctx, or "".
func BatchFrom(ctx context.Context) string {
	id, _ := ctx.Value(batchKey{}).(string)
	return id
}
