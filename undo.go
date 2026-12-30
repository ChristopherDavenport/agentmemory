package agentmemory

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// undoBatch begins the [Change.Batch] of the writes [Undo] makes: it and the
// name of the batch they take back. It marks them for the next Undo, which
// takes none of them back.
const undoBatch = "undo/"

// Undone is what [Undo] did.
type Undone struct {
	// Batch is the batch taken back, and At when it last wrote. Batch is ""
	// when no batch had anything left to take back.
	Batch string
	At    time.Time
	// Changes are the records of the undo's own writes: an entry put back
	// as it was before the batch, or a tombstone for one the batch created.
	Changes []Change
	// Left names the entries of the batch that were not put back, as
	// "scope/name": something else wrote them since, or what they held
	// before cannot be read from the journal. When no batch was taken back
	// it names those of every batch there is, which is why none was.
	Left []string
}

// Undo takes back the latest batch whose name begins with prefix and that
// still has something to take back, see [WithBatch]: each entry it changed
// goes back to the content and metadata it held before. An entry something
// else wrote since, with the same content too, is left, and named in
// [Undone.Left]; a batch all of whose entries are left is passed over for the
// one before it. A second Undo so takes back the batch before.
//
// The prefix is matched as a string: one that names a kind of batch ends in
// "/", since "pass/1" also begins "pass/10". With "" any batch is taken.
//
// It reads which batches there are, and what they replaced, from the
// journal, whole. Its writes are conditional on the state the batch left,
// so a save that lands while it runs is left too, and each names as its own
// batch "undo/" and the batch it takes back. No Undo takes those back.
//
// A journal record that cannot be read does not stop it; the errors are
// returned, joined, beside what was done, as is the error of a write that
// failed, which does stop it.
func Undo(ctx context.Context, s Store, prefix string) (Undone, error) {
	batches, err := readBatches(ctx, s, prefix)
	u := undoer{s: s, now: map[ownKey]*Entry{}}
	var passed []string
	for _, b := range batches {
		todo, left, gerr := u.todo(ctx, b)
		if gerr != nil {
			return Undone{}, errors.Join(gerr, err)
		}
		if len(todo) == 0 {
			for _, name := range left {
				if !slices.Contains(passed, name) {
					passed = append(passed, name)
				}
			}
			continue
		}
		out := Undone{Batch: b.id, At: b.at, Left: left}
		wctx := WithBatch(ctx, undoBatch+b.id)
		for _, w := range todo {
			c, werr := w.revert(wctx, s)
			switch {
			case errors.Is(werr, ErrConflict), errors.Is(werr, ErrNotFound):
				out.Left = append(out.Left, w.key.String())
			case werr != nil:
				return out, errors.Join(werr, err)
			default:
				out.Changes = append(out.Changes, *c)
			}
		}
		return out, err
	}
	return Undone{Left: passed}, err
}

func (k ownKey) String() string { return string(k.scope) + "/" + k.name }

// batch is one batch as the journal tells it.
type batch struct {
	id    string
	at    time.Time
	last  uint64 // the seq of its last record
	order []*span
	spans map[ownKey]*span
}

// span is what a batch did to one entry: what it found and what it left,
// each nil for no live entry.
type span struct {
	key           ownKey
	before, after *Entry
	// found is the seq of the record that left before, and last that of the
	// batch's own last one.
	found, last uint64
	// lost says before cannot be told, mixed that another write came between
	// two of the batch's, or after them when they changed the entry, and
	// undone that an undo of the batch has put the entry back.
	lost, mixed, undone bool
}

// readBatches reads the batches under prefix from s's journal, the latest
// first.
func readBatches(ctx context.Context, s Store, prefix string) ([]*batch, error) {
	byID := map[string]*batch{}
	// state is what an entry holds, and the seq of the record it holds it by:
	// after an undo, the one that left what the undo put back.
	type state struct {
		e   *Entry
		seq uint64
	}
	held := map[ownKey]state{}
	var errs []error
	for c, err := range s.Journal(ctx, 0) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		k := ownKey{c.Entry.Scope, c.Entry.Name}
		was, now := held[k], state{seq: c.Seq}
		if !c.Entry.Deleted {
			e := c.Entry
			now.e = &e
		}
		if id, ok := strings.CutPrefix(c.Batch, undoBatch); ok {
			if b := byID[id]; b != nil && b.spans[k] != nil {
				b.spans[k].undone, now.seq = true, b.spans[k].found
			}
		} else if c.Batch != "" {
			b := byID[c.Batch]
			if b == nil {
				b = &batch{id: c.Batch, spans: map[ownKey]*span{}}
				byID[c.Batch] = b
			}
			b.at, b.last = c.At, c.Seq
			sp := b.spans[k]
			if sp == nil || sp.undone {
				sp = &span{key: k, before: was.e, found: was.seq, lost: hashOf(was.e) != c.Replaced}
				b.spans[k] = sp
				b.order = append(b.order, sp)
			} else if sp.last != was.seq {
				sp.mixed = true
			}
			sp.after, sp.last = now.e, c.Seq
		}
		held[k] = now
	}
	out := make([]*batch, 0, len(byID))
	for id, b := range byID {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		for _, sp := range b.order {
			sp.mixed = sp.mixed || !same(sp.before, sp.after) && held[sp.key].seq != sp.last
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b *batch) int { return cmp.Compare(b.last, a.last) })
	return out, errors.Join(errs...)
}

// undoer reads each entry the store holds now once.
type undoer struct {
	s   Store
	now map[ownKey]*Entry
}

// todo is what of b can be put back, and the names of what cannot.
func (u undoer) todo(ctx context.Context, b *batch) (todo []*span, left []string, err error) {
	for _, sp := range b.order {
		if sp.undone || !sp.lost && !sp.mixed && same(sp.before, sp.after) {
			continue
		}
		cur, ok := u.now[sp.key]
		if !ok {
			cur, err = u.s.Get(ctx, sp.key.scope, sp.key.name)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, nil, err
			}
			u.now[sp.key] = cur
		}
		if sp.lost || sp.mixed || !same(cur, sp.after) {
			left = append(left, sp.key.String())
			continue
		}
		todo = append(todo, sp)
	}
	return todo, left, nil
}

// revert puts the entry back as it was, on the condition that it is still
// what the batch left.
func (sp *span) revert(ctx context.Context, s Store) (*Change, error) {
	still := []PutOption{IfHash(hashOf(sp.after)), IfMetaHash(metaHashOf(sp.after))}
	if sp.before == nil {
		return s.Forget(ctx, sp.key.scope, sp.key.name, still...)
	}
	return s.Put(ctx, Entry{Scope: sp.key.scope, Name: sp.key.name, Content: sp.before.Content, Meta: sp.before.Meta}, still...)
}

// same reports whether a and b, each nil for no live entry, hold the same
// content and metadata.
func same(a, b *Entry) bool {
	return (a == nil) == (b == nil) && hashOf(a) == hashOf(b) && metaHashOf(a) == metaHashOf(b)
}

func hashOf(e *Entry) string {
	if e == nil {
		return ""
	}
	return e.Hash
}

// metaHashOf computes the hash, which a record written before it was
// defined does not carry.
func metaHashOf(e *Entry) string {
	if e == nil {
		return ""
	}
	return MetaHash(e.Meta)
}
