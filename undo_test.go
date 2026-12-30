package agentmemory

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"testing"
)

// write is one step of a journal: content "" is a forget.
type write struct{ batch, name, content, description string }

func apply(t *testing.T, s Store, steps []write) {
	t.Helper()
	for _, w := range steps {
		ctx := WithBatch(t.Context(), w.batch)
		var err error
		if w.content == "" {
			_, err = s.Forget(ctx, "user", w.name)
		} else {
			e := Entry{Scope: "user", Name: w.name, Content: w.content}
			if w.description != "" {
				e.Meta = map[string]string{MetaDescription: w.description}
			}
			_, err = s.Put(ctx, e)
		}
		if err != nil {
			t.Fatalf("%+v: %v", w, err)
		}
	}
}

func holds(t *testing.T, s Store) string {
	t.Helper()
	es, err := s.List(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, strings.TrimSuffix(e.Name+"="+e.Content+"/"+e.Description(), "/"))
	}
	return strings.Join(out, " ")
}

func TestUndo(t *testing.T) {
	type step struct {
		batch string // the batch taken back, "" for none
		left  []string
		holds string
	}
	for _, tt := range []struct {
		name   string
		writes []write
		prefix string
		undo   []step
	}{
		{"nothing written in a batch", []write{{"", "a", "1", ""}}, "pass/", []step{{"", nil, "a=1"}}},
		{"another kind of batch", []write{{"import/1", "a", "1", ""}}, "pass/", []step{{"", nil, "a=1"}}},
		{"the latest, then the one before, on one entry",
			[]write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}, {"pass/2", "a", "3", ""}}, "pass/",
			[]step{{"pass/2", nil, "a=2"}, {"pass/1", nil, "a=1"}, {"", nil, "a=1"}}},
		{"several writes of one entry go back to before the first",
			[]write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}, {"pass/1", "a", "", ""}, {"pass/1", "a", "3", ""}}, "pass/",
			[]step{{"pass/1", nil, "a=1"}}},
		{"made and forgotten is nothing to take back",
			[]write{{"pass/1", "b", "1", ""}, {"pass/2", "a", "1", ""}, {"pass/2", "a", "", ""}}, "pass/",
			[]step{{"pass/1", nil, ""}}},
		{"a batch all of whose entries changed since is passed over",
			[]write{{"pass/1", "a", "1", ""}, {"pass/2", "b", "1", ""}, {"", "b", "2", ""}}, "pass/",
			[]step{{"pass/1", nil, "b=2"}, {"", []string{"user/b"}, "b=2"}}},
		{"what it leaves is the batch's own, each time",
			[]write{{"pass/1", "a", "1", ""}, {"pass/1", "x", "1", ""}, {"pass/2", "b", "1", ""}, {"pass/2", "x", "2", ""}, {"", "x", "3", ""}}, "pass/",
			[]step{{"pass/2", []string{"user/x"}, "a=1 x=3"}, {"pass/1", []string{"user/x"}, "x=3"}, {"", []string{"user/x"}, "x=3"}}},
		{"set back by hand to what a batch had left",
			[]write{{"pass/1", "a", "1", ""}, {"pass/2", "a", "2", ""}, {"", "a", "1", ""}}, "pass/",
			[]step{{"", []string{"user/a"}, "a=1"}}},
		{"another kind of batch undone in between gives the state back",
			[]write{{"pass/1", "a", "1", ""}, {"import/1", "a", "2", ""}, {"undo/import/1", "a", "1", ""}}, "pass/",
			[]step{{"pass/1", nil, ""}, {"", nil, ""}}},
		{"written by the batch again after its undo",
			[]write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}, {"undo/pass/1", "a", "1", ""}, {"pass/1", "a", "3", ""}}, "pass/",
			[]step{{"pass/1", nil, "a=1"}, {"", nil, "a=1"}}},
		{"written by the batch again after its undo and a hand",
			[]write{{"pass/1", "a", "2", ""}, {"undo/pass/1", "a", "", ""}, {"", "a", "1", ""}, {"pass/1", "a", "3", ""}}, "pass/",
			[]step{{"pass/1", nil, "a=1"}, {"", nil, "a=1"}}},
		{"a description changed since",
			[]write{{"pass/1", "a", "1", ""}, {"pass/1", "b", "1", ""}, {"", "a", "1", "theirs"}}, "pass/",
			[]step{{"pass/1", []string{"user/a"}, "a=1/theirs"}}},
		{"a batch that changed the description alone",
			[]write{{"", "a", "1", "old"}, {"pass/1", "a", "1", "new"}}, "pass/",
			[]step{{"pass/1", nil, "a=1/old"}}},
		{"another write between two of the batch's",
			[]write{{"pass/1", "a", "1", ""}, {"pass/1", "b", "1", ""}, {"", "a", "2", ""}, {"pass/1", "a", "3", ""}}, "pass/",
			[]step{{"pass/1", []string{"user/a"}, "a=3"}}},
		{"another write between two that end where the batch began",
			[]write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}, {"", "a", "5", ""}, {"pass/1", "a", "1", ""}}, "pass/",
			[]step{{"", []string{"user/a"}, "a=1"}}},
		{"changed since, where the batch had changed nothing",
			[]write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}, {"pass/1", "a", "1", ""}, {"", "a", "5", ""}}, "pass/",
			[]step{{"", nil, "a=5"}}},
		{"written again as the batch left it, after the undo",
			[]write{{"pass/1", "a", "1", ""}}, "pass/",
			[]step{{"pass/1", nil, ""}, {"", nil, ""}}},
		{"any batch, and never the undo's own",
			[]write{{"import/1", "a", "1", ""}, {"pass/1", "a", "2", ""}}, "",
			[]step{{"pass/1", nil, "a=1"}, {"import/1", nil, ""}, {"", nil, ""}}},
		{"an undo is not taken back",
			[]write{{"pass/1", "a", "1", ""}, {"undo/pass/1", "a", "", ""}}, "undo/",
			[]step{{"", nil, ""}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := NewMemStore()
			apply(t, s, tt.writes)
			for i, want := range tt.undo {
				got, err := Undo(t.Context(), s, tt.prefix)
				if err != nil {
					t.Fatal(err)
				}
				if got.Batch != want.batch || !slices.Equal(got.Left, want.left) || holds(t, s) != want.holds {
					t.Errorf("undo %d = %q, left %q, holding %q; want %+v", i, got.Batch, got.Left, holds(t, s), want)
				}
			}
		})
	}
	// Put back by hand after its undo, the entry is the person's.
	s := NewMemStore()
	apply(t, s, []write{{"pass/1", "a", "1", ""}})
	if _, err := Undo(t.Context(), s, "pass/"); err != nil {
		t.Fatal(err)
	}
	apply(t, s, []write{{"", "a", "1", ""}})
	if got, err := Undo(t.Context(), s, "pass/"); err != nil || got.Batch != "" || holds(t, s) != "a=1" {
		t.Errorf("Undo = %+v, %v, holding %q; want what the person put back left alone", got, err, holds(t, s))
	}
}

// undoStore is a store whose journal starts with a record that cannot be
// read, when damaged, and whose entry a another writer changes just before
// the undo's write, when raced.
type undoStore struct {
	*MemStore
	damaged bool
	raced   func()
}

var errDamage = errors.New("damaged")

func (s *undoStore) Journal(ctx context.Context, after uint64) iter.Seq2[Change, error] {
	return func(yield func(Change, error) bool) {
		for c, err := range s.MemStore.Journal(ctx, after) {
			if s.damaged && c.Seq == 1 {
				c, err = Change{}, errDamage
			}
			if !yield(c, err) {
				return
			}
		}
	}
}

func (s *undoStore) Put(ctx context.Context, e Entry, opts ...PutOption) (*Change, error) {
	if s.raced != nil {
		s.raced()
	}
	return s.MemStore.Put(ctx, e, opts...)
}

// What the batch replaced is in a record that cannot be read: the entry is
// left rather than guessed at, the rest goes back, and the damage is told.
func TestUndoPastDamage(t *testing.T) {
	s := &undoStore{MemStore: NewMemStore(), damaged: true}
	apply(t, s, []write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}, {"pass/1", "b", "1", ""}})
	got, err := Undo(t.Context(), s, "pass/")
	if !errors.Is(err, errDamage) {
		t.Errorf("err = %v, want the damage", err)
	}
	if got.Batch != "pass/1" || !slices.Equal(got.Left, []string{"user/a"}) || holds(t, s) != "a=2" {
		t.Errorf("Undo = %+v, holding %q", got, holds(t, s))
	}
}

func TestUndoNeverOverwritesARacingSave(t *testing.T) {
	s := &undoStore{MemStore: NewMemStore()}
	apply(t, s, []write{{"", "a", "1", ""}, {"pass/1", "a", "2", ""}})
	s.raced = func() { apply(t, s.MemStore, []write{{"", "a", "theirs", ""}}) }
	got, err := Undo(t.Context(), s, "pass/")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Changes) != 0 || !slices.Equal(got.Left, []string{"user/a"}) || holds(t, s) != "a=theirs" {
		t.Errorf("Undo = %+v, holding %q; want the racing save left", got, holds(t, s))
	}
}

// A project's scope is the same for every program: these are the names
// dax has written stores under.
func TestProjectScope(t *testing.T) {
	long := strings.Repeat("x", 80)
	for _, tt := range []struct{ base, key, want string }{
		{"My Project", "/home/u/My Project", "project-my-project-"},
		{"/", "/", "project-"},
		{"übung", "k", "project-bung-"},
		{long, long, "project-" + strings.Repeat("x", 32) + "-"},
	} {
		got := ProjectScope(tt.base, tt.key)
		if want := tt.want + strings.TrimPrefix(Hash(tt.key), "sha256:")[:8]; string(got) != want {
			t.Errorf("ProjectScope(%q) = %q, want %q", tt.base, got, want)
		}
		if arch := ArchiveScope(got); !ValidScope(got) || !ValidScope(arch) || arch != got+"-archive" {
			t.Errorf("%q and %q are not scopes", got, arch)
		}
	}
}
