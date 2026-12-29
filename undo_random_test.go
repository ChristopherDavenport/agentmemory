package agentmemory

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// cutStore fails every write after n more, when n >= 0.
type cutStore struct {
	Store
	n int
}

var errCut = errors.New("cut")

func (c *cutStore) tick() error {
	if c.n == 0 {
		return errCut
	}
	c.n--
	return nil
}

func (c *cutStore) Put(ctx context.Context, e Entry, o ...PutOption) (*Change, error) {
	if err := c.tick(); err != nil {
		return nil, err
	}
	return c.Store.Put(ctx, e, o...)
}

func (c *cutStore) Forget(ctx context.Context, s Scope, n string, o ...PutOption) (*Change, error) {
	if err := c.tick(); err != nil {
		return nil, err
	}
	return c.Store.Forget(ctx, s, n, o...)
}

// Over random writes by a person and four batches, with an Undo now and then,
// some cut after a write or two: an Undo changes only what the batch it takes
// back wrote last, so never what the person did, puts it back as the batch
// found it, and names in Left what of that batch it did not put back.
func TestUndoRandom(t *testing.T) {
	// held is what an entry holds and which batch wrote it, "" the person.
	type held struct{ val, by string }
	names := []string{"a", "b", "c"}
	batches := []string{"pass/x/1", "pass/x/2", "pass/y/1", "imp/1"}
	prefixes := []string{"", "pass/", "pass/x/", "pass/y/", "imp/", "pass/x/1"}
	for seed := range uint64(1000) {
		r := rand.New(rand.NewPCG(seed, 1))
		s := &cutStore{Store: NewMemStore(), n: -1}
		now := map[string]held{}
		found := map[string]held{} // by batch and name, what the batch found
		var log []string
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("seed %d: %s\n%s", seed, fmt.Sprintf(format, args...), strings.Join(log, "\n"))
		}
		get := func(n string) string {
			e, err := s.Get(t.Context(), "user", n)
			if errors.Is(err, ErrNotFound) {
				return ""
			}
			if err != nil {
				t.Fatal(err)
			}
			return e.Content + "|" + e.Description()
		}
		for range 25 {
			if r.IntN(4) > 0 {
				w := write{name: names[r.IntN(len(names))]}
				if r.IntN(3) > 0 {
					w.batch = batches[r.IntN(len(batches))]
				}
				if was := now[w.name]; was.val == "" || r.IntN(4) > 0 {
					w.content = fmt.Sprint(r.IntN(3))
					if r.IntN(3) == 0 {
						w.description = "d"
					}
				}
				apply(t, s, []write{w})
				log = append(log, fmt.Sprintf("%+v", w))
				if w.batch != "" && now[w.name].by != w.batch {
					found[w.batch+" "+w.name] = now[w.name]
				}
				now[w.name] = held{get(w.name), w.batch}
				continue
			}
			before := map[string]string{}
			for _, n := range names {
				before[n] = get(n)
			}
			prefix, cut := prefixes[r.IntN(len(prefixes))], -1
			if r.IntN(3) == 0 {
				cut = r.IntN(3)
			}
			s.n = cut
			u, err := Undo(t.Context(), s, prefix)
			s.n = -1
			log = append(log, fmt.Sprintf("Undo(%q) cut at %d: %q, left %v, %d changes, %v", prefix, cut, u.Batch, u.Left, len(u.Changes), err))
			if err != nil && !errors.Is(err, errCut) {
				t.Fatal(err)
			}
			if !strings.HasPrefix(u.Batch, prefix) && u.Batch != "" {
				fail("it took back another prefix")
			}
			for _, n := range names {
				after, h := get(n), now[n]
				was := found[h.by+" "+n]
				changed := slices.ContainsFunc(u.Changes, func(c Change) bool { return c.Entry.Name == n })
				switch {
				case changed && (h.by == "" || h.by != u.Batch):
					fail("it changed %s, which %q wrote last", n, h.by)
				case changed && after != was.val:
					fail("it left %s as %q, the batch found %q", n, after, was.val)
				case changed:
					now[n] = was
				case after != before[n]:
					fail("%s went from %q to %q with no change named", n, before[n], after)
				case u.Batch != "" && err == nil && h.by == u.Batch && h.val != was.val && !slices.Contains(u.Left, "user/"+n):
					fail("%s of the batch is neither put back nor named", n)
				}
			}
		}
	}
}
