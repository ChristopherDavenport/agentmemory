package filestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChristopherDavenport/agentmemory"
	"github.com/ChristopherDavenport/agentmemory/storetest"
)

func TestStore(t *testing.T) {
	storetest.Run(t, storetest.Options{
		New: func(t *testing.T) agentmemory.Store {
			s, err := Open(filepath.Join(t.TempDir(), "memory"))
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		Reopen: func(t *testing.T, s agentmemory.Store) agentmemory.Store {
			again, err := Open(s.(*Store).Dir())
			if err != nil {
				t.Fatal(err)
			}
			return again
		},
	})
}

func TestStoreSmallBound(t *testing.T) {
	storetest.Run(t, storetest.Options{
		New: func(t *testing.T) agentmemory.Store {
			s, err := Open(t.TempDir(), WithMaxEntryBytes(256))
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
	})
}

var fixed = time.Date(2026, 9, 20, 10, 0, 0, 123456789, time.UTC)

func open(t *testing.T, opts ...Option) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "memory"), append([]Option{WithClock(func() time.Time { return fixed })}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestLayout checks the files a person sees: the entry with its
// frontmatter, the index, the journal line and the lock's absence.
func TestLayout(t *testing.T) {
	ctx := agentmemory.WithSession(context.Background(), "sess-1")
	s := open(t)
	e := agentmemory.Entry{Scope: "user", Name: "style", Content: "Short answers.\n", Meta: map[string]string{"type": "feedback", "description": "How to answer"}}
	if _, err := s.Put(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "bare", Content: "no newline"}); err != nil {
		t.Fatal(err)
	}
	wantEntry := "---\nname: style\nupdated: 2026-09-20T10:00:00.123456789Z\ndescription: How to answer\ntype: feedback\n---\nShort answers.\n"
	if got := readFile(t, filepath.Join(s.Dir(), "user", "style.md")); got != wantEntry {
		t.Errorf("style.md =\n%s\nwant\n%s", got, wantEntry)
	}
	if got := readFile(t, filepath.Join(s.Dir(), "user", "bare.md")); !strings.HasSuffix(got, "\n---\nno newline") {
		t.Errorf("bare.md = %q", got)
	}
	wantIndex := "# user\n\n- [bare](bare.md)\n- [style](style.md) — How to answer\n"
	if got := readFile(t, filepath.Join(s.Dir(), "user", "INDEX.md")); got != wantIndex {
		t.Errorf("INDEX.md =\n%s\nwant\n%s", got, wantIndex)
	}
	journal := readFile(t, filepath.Join(s.Dir(), "journal.jsonl"))
	lines := strings.Split(strings.TrimSuffix(journal, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("journal has %d lines: %q", len(lines), journal)
	}
	var c agentmemory.Change
	if err := json.Unmarshal([]byte(lines[0]), &c); err != nil {
		t.Fatal(err)
	}
	if c.Seq != 1 || c.Session != "sess-1" || c.Prev != "" || c.Entry.Name != "style" || c.Entry.Hash != agentmemory.Hash(e.Content) || !c.At.Equal(fixed) {
		t.Errorf("journal record = %+v", c)
	}
	if _, err := os.Stat(s.lockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lock left behind: %v", err)
	}
	// The cursor beside the journal: where the store has read to, and
	// the hashes it knows, so a person's edit is noticed without
	// reading the journal again.
	var state journalState
	if err := json.Unmarshal([]byte(readFile(t, s.statePath())), &state); err != nil {
		t.Fatal(err)
	}
	if state.Seq != 2 || state.Off != int64(len(journal)) || len(state.Entries) != 2 {
		t.Errorf("state = %+v, journal is %d bytes", state, len(journal))
	}
	if got := state.Entries["user/style"]; got.Hash != agentmemory.Hash(e.Content) || got.Meta == "" {
		t.Errorf("state entry = %+v", got)
	}
	if _, err := s.Forget(ctx, "user", "style"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), "user", "style.md")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("forgotten file remains: %v", err)
	}
	if got := readFile(t, filepath.Join(s.Dir(), "user", "INDEX.md")); got != "# user\n\n- [bare](bare.md)\n" {
		t.Errorf("INDEX.md after Forget =\n%s", got)
	}
	if _, err := s.Forget(ctx, "user", "bare"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(s.Dir(), "user", "INDEX.md")); got != "# user\n\nNo entries.\n" {
		t.Errorf("INDEX.md after last Forget =\n%s", got)
	}
	// Temporary files never linger.
	entries, _ := os.ReadDir(filepath.Join(s.Dir(), "user"))
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".tmp-") {
			t.Errorf("temporary file left: %s", de.Name())
		}
	}
}

// TestHandWritten reads files a person made: no frontmatter, an
// unknown key, a name that is not kebab-case, a stray directory.
func TestHandWritten(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	dir := filepath.Join(s.Dir(), "user")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"plain.md":    "Just content.\n",
		"keys.md":     "---\nname: wrong\nType: Ignored\ndescription:   padded  \nweird line\n---\nBody\n",
		"Notes.md":    "not an entry",
		"rule.md":     "---\nnot frontmatter, a rule\n",
		"README.txt":  "not an entry either",
		"INDEX.md":    "# user\n",
		"empty-fm.md": "---\n---\nafter an empty block",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	es, err := s.List(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]agentmemory.Entry{}
	for _, e := range es {
		got[e.Name] = e
	}
	if len(got) != 4 {
		t.Errorf("List = %d entries %v, want plain, keys, rule, empty-fm", len(got), keysOf(got))
	}
	if e := got["plain"]; e.Content != "Just content.\n" || e.Meta != nil || e.Updated.IsZero() {
		t.Errorf("plain = %+v", e)
	}
	if e := got["keys"]; e.Content != "Body\n" || len(e.Meta) != 1 || e.Meta["description"] != "padded" {
		t.Errorf("keys = %+v", e)
	}
	if e := got["rule"]; e.Content != files["rule.md"] {
		t.Errorf("rule = %+v", e)
	}
	if e := got["empty-fm"]; e.Content != "after an empty block" {
		t.Errorf("empty-fm = %+v", e)
	}
	if _, err := s.Get(ctx, "user", "Notes"); !errors.Is(err, agentmemory.ErrInvalid) {
		t.Errorf("Get(Notes) = %v, want ErrInvalid", err)
	}
	if _, err := s.Get(ctx, "../user", "plain"); !errors.Is(err, agentmemory.ErrInvalid) {
		t.Errorf("Get(../user) = %v, want ErrInvalid", err)
	}
}

func keysOf(m map[string]agentmemory.Entry) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestReconcile(t *testing.T) {
	ctx := agentmemory.WithSession(context.Background(), "sess-1")
	s := open(t)
	for _, e := range []agentmemory.Entry{
		{Scope: "user", Name: "edited", Content: "before", Meta: map[string]string{"description": "d"}},
		{Scope: "user", Name: "removed", Content: "gone"},
		{Scope: "user", Name: "same", Content: "same"},
		{Scope: "project", Name: "forgotten", Content: "x"},
	} {
		if _, err := s.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Forget(ctx, "project", "forgotten"); err != nil {
		t.Fatal(err)
	}
	// Nothing changed outside: nothing to reconcile.
	if changes, err := s.Reconcile(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("Reconcile on a clean store = %v, %v", changes, err)
	}
	// A person edits, adds, removes and revives.
	write := func(scope, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(s.Dir(), scope, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("user", "edited", "---\nname: edited\ndescription: d\n---\nafter")
	write("user", "added", "By hand.\n")
	write("project", "forgotten", "revived")
	write("project", "too-big", strings.Repeat("x", agentmemory.DefaultMaxEntryBytes+1))
	if err := os.Remove(filepath.Join(s.Dir(), "user", "removed.md")); err != nil {
		t.Fatal(err)
	}
	changes, err := s.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range changes {
		if c.Source != agentmemory.SourceReconciled {
			t.Errorf("%s/%s: Source = %q, want %q", c.Entry.Scope, c.Entry.Name, c.Source, agentmemory.SourceReconciled)
		}
		got = append(got, fmt.Sprintf("%d %s/%s deleted=%v prev=%v session=%q", c.Seq, c.Entry.Scope, c.Entry.Name, c.Entry.Deleted, c.Prev != "", c.Session))
	}
	want := []string{
		"6 project/forgotten deleted=false prev=false session=\"\"",
		"7 user/added deleted=false prev=false session=\"\"",
		"8 user/edited deleted=false prev=true session=\"\"",
		"9 user/removed deleted=true prev=true session=\"\"",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("Reconcile =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if changes[2].Prev != agentmemory.Hash("before") || changes[2].Entry.Hash != agentmemory.Hash("after") {
		t.Errorf("edited: prev %s hash %s", changes[2].Prev, changes[2].Entry.Hash)
	}
	if changes[3].Entry.Content != "gone" {
		t.Errorf("removed tombstone content = %q", changes[3].Entry.Content)
	}
	// The journal now agrees with the files, so a second run is a no-op,
	// and the indexes list what is there.
	if again, err := s.Reconcile(ctx); err != nil || len(again) != 0 {
		t.Errorf("second Reconcile = %v, %v", again, err)
	}
	if got := readFile(t, filepath.Join(s.Dir(), "user", "INDEX.md")); got != "# user\n\n- [added](added.md)\n- [edited](edited.md) — d\n- [same](same.md)\n" {
		t.Errorf("INDEX.md after Reconcile =\n%s", got)
	}
	// The store's own writes continue the sequence.
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "next", Content: "n"}); err != nil {
		t.Fatal(err)
	}
	var last agentmemory.Change
	for c, err := range s.Journal(ctx, 0) {
		if err != nil {
			t.Fatal(err)
		}
		last = c
	}
	if last.Seq != 10 || last.Entry.Name != "next" {
		t.Errorf("last record = %+v", last)
	}
}

// TestReconcileClosesTheGap is the case Reconcile alone could not
// reach: the agent writes over a person's edit before anything has
// reconciled. The person's version is recorded first, by nobody, so
// the chain is whole and nothing they wrote is lost.
func TestReconcileClosesTheGap(t *testing.T) {
	ctx := agentmemory.WithSession(context.Background(), "sess-agent")
	s := open(t)
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "profile", Content: "Chris. Timezone Europe/London.\n"}); err != nil {
		t.Fatal(err)
	}
	// A person edits the file by hand.
	byHand := "---\nname: profile\n---\nChris. Prefers Go. Timezone Europe/London.\n"
	if err := os.WriteFile(filepath.Join(s.Dir(), "user", "profile.md"), []byte(byHand), 0o644); err != nil {
		t.Fatal(err)
	}
	// The agent writes over it without reconciling first.
	rec, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "profile", Content: "Chris. Lives in Bristol.\n"})
	if err != nil {
		t.Fatal(err)
	}
	changes := journalOf(t, s)
	if len(changes) != 3 {
		t.Fatalf("journal = %d records, want the write, the person's version and the write over it", len(changes))
	}
	person := changes[1]
	if person.Source != agentmemory.SourceReconciled || person.Session != "" ||
		person.Entry.Content != "Chris. Prefers Go. Timezone Europe/London.\n" ||
		person.Prev != changes[0].Entry.Hash || person.Replaced != changes[0].Entry.Hash {
		t.Errorf("the person's version = %+v", person)
	}
	if rec.Seq != 3 || rec.Prev != person.Entry.Hash || rec.Replaced != person.Entry.Hash || rec.Session != "sess-agent" {
		t.Errorf("the agent's write = %+v", rec)
	}
	// The chain is whole, so an auditor finds no gap.
	if lost, err := agentmemory.LostUpdates(ctx, s, 0); err != nil || len(lost) != 0 {
		t.Errorf("LostUpdates = %+v, %v", lost, err)
	}
	// And a Reconcile afterwards has nothing to add.
	if again, err := s.Reconcile(ctx); err != nil || len(again) != 0 {
		t.Errorf("Reconcile after the write = %v, %v", again, err)
	}
	// The same holds for a file a person removed and for one they
	// added, when the agent writes to the name next.
	if err := os.Remove(filepath.Join(s.Dir(), "user", "profile.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "profile", Content: "Chris.\n"}); err != nil {
		t.Fatal(err)
	}
	changes = journalOf(t, s)
	tomb := changes[3]
	if !tomb.Entry.Deleted || tomb.Source != agentmemory.SourceReconciled || tomb.Session != "" ||
		tomb.Entry.Content != "Chris. Lives in Bristol.\n" {
		t.Errorf("the tombstone for the file the person removed = %+v", tomb)
	}
	if last := changes[4]; last.Prev != "" || last.Replaced != "" || last.Session != "sess-agent" {
		t.Errorf("the write after it = %+v", last)
	}
	if lost, err := agentmemory.LostUpdates(ctx, s, 0); err != nil || len(lost) != 0 {
		t.Errorf("LostUpdates after the removal = %+v, %v", lost, err)
	}
}

// TestReconcileReadsFromItsCursor checks that Reconcile reads the
// journal from where it left off and not from the beginning: a record
// it has already seen is damaged in place, and a run that re-read the
// journal would lose what that record said and report the entry as one
// a person had added.
func TestReconcileReadsFromItsCursor(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for _, name := range []string{"one", "two", "three"} {
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: name, Content: name + "\n"}); err != nil {
			t.Fatal(err)
		}
	}
	if changes, err := s.Reconcile(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("Reconcile on a clean store = %v, %v", changes, err)
	}
	if _, err := os.Stat(s.statePath()); err != nil {
		t.Fatalf("no cursor beside the journal: %v", err)
	}
	// Damage the second record in place, keeping the file's length so
	// the offsets after it still hold and the first line, which the
	// cursor is identified by, is untouched.
	data := []byte(readFile(t, s.journalPath()))
	first := bytes.IndexByte(data, '\n') + 1
	second := first + bytes.IndexByte(data[first:], '\n')
	copy(data[first:second], bytes.Repeat([]byte("x"), second-first))
	if err := os.WriteFile(s.journalPath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if changes, err := s.Reconcile(ctx); err != nil || len(changes) != 0 {
		t.Errorf("Reconcile read the journal again: %v, %v", changes, err)
	}
	// A run that finds nothing to do and has nothing to catch up on
	// writes no cursor either, so the call a product makes before every
	// render costs a read and no write.
	before, err := os.Stat(s.statePath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(s.statePath())
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("a Reconcile with nothing to do rewrote the cursor")
	}
	// Without the cursor it does read the journal whole, and then the
	// damaged record is a record it never saw.
	if err := os.Remove(s.statePath()); err != nil {
		t.Fatal(err)
	}
	changes, err := s.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Entry.Name != "two" || changes[0].Source != agentmemory.SourceReconciled {
		t.Errorf("Reconcile without a cursor = %+v", changes)
	}
	// And a cursor it had to rebuild is written back, whatever it
	// found, or every later run rebuilds it again.
	if _, err := os.Stat(s.statePath()); err != nil {
		t.Errorf("the rebuilt cursor was not written: %v", err)
	}
	if err := os.Remove(s.statePath()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.statePath()); err != nil {
		t.Errorf("a rebuild that found nothing wrote no cursor: %v", err)
	}
}

// TestFailedWriteJournalsNothing holds Put and Forget to what the
// contract says: a write that fails writes nothing. The record of a
// person's edit is part of the write, so it waits for the entry file
// to land; a scope directory this process cannot write is the failure
// that used to leave the journal a record longer.
func TestFailedWriteJournalsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only directory")
	}
	ctx := agentmemory.WithSession(context.Background(), "sess-agent")
	s := open(t)
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "profile", Content: "Chris.\n"}); err != nil {
		t.Fatal(err)
	}
	// A person edits the file, so the next write has that to record.
	if err := os.WriteFile(filepath.Join(s.Dir(), "user", "profile.md"), []byte("---\nname: profile\n---\nChris. Prefers Go.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scope := filepath.Join(s.Dir(), "user")
	if err := os.Chmod(scope, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(scope, 0o755) })
	before := len(journalOf(t, s))
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "profile", Content: "Chris. Lives in Bristol.\n"}); err == nil {
		t.Fatal("Put into a directory this process cannot write succeeded")
	}
	if after := len(journalOf(t, s)); after != before {
		t.Errorf("a failed Put grew the journal from %d records to %d", before, after)
	}
	if _, err := s.Forget(ctx, "user", "profile"); err == nil {
		t.Fatal("Forget from a directory this process cannot write succeeded")
	}
	if after := len(journalOf(t, s)); after != before {
		t.Errorf("a failed Forget grew the journal from %d records to %d", before, after)
	}
	// With the directory writable again, the person's edit is still
	// there to be recorded.
	if err := os.Chmod(scope, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "profile", Content: "Chris. Lives in Bristol.\n"}); err != nil {
		t.Fatal(err)
	}
	changes := journalOf(t, s)
	if len(changes) != before+2 {
		t.Fatalf("journal = %d records, want the person's version and the write", len(changes))
	}
	if person := changes[before]; person.Source != agentmemory.SourceReconciled || person.Entry.Content != "Chris. Prefers Go.\n" {
		t.Errorf("the person's version = %+v", person)
	}
	if lost, err := agentmemory.LostUpdates(ctx, s, 0); err != nil || len(lost) != 0 {
		t.Errorf("LostUpdates = %+v, %v", lost, err)
	}
}

// TestCursorNoticesANewJournal replaces the journal with another one
// that is no shorter, as a backup restored over it or a merge would.
// The cursor's offset then points into the middle of a record that is
// not the one it was written for, and the hashes it holds are about
// records this journal does not have, so it has to be rebuilt: the
// cursor names the journal's first line for exactly this.
func TestCursorNoticesANewJournal(t *testing.T) {
	ctx := context.Background()
	mine := open(t)
	for _, name := range []string{"a-one", "a-two"} {
		if _, err := mine.Put(ctx, agentmemory.Entry{Scope: "user", Name: name, Content: name + "\n"}); err != nil {
			t.Fatal(err)
		}
	}
	if changes, err := mine.Reconcile(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("Reconcile on a clean store = %v, %v", changes, err)
	}
	// Another store's journal, longer than this one's and about other
	// entries.
	other := open(t)
	for _, name := range []string{"b-one", "b-two", "b-three", "b-four"} {
		if _, err := other.Put(ctx, agentmemory.Entry{Scope: "user", Name: name, Content: strings.Repeat(name+" ", 8)}); err != nil {
			t.Fatal(err)
		}
	}
	replacement := []byte(readFile(t, other.journalPath()))
	if mineLen := len(readFile(t, mine.journalPath())); len(replacement) < mineLen {
		t.Fatalf("the replacement journal is %d bytes, shorter than %d", len(replacement), mineLen)
	}
	if err := os.WriteFile(mine.journalPath(), replacement, 0o644); err != nil {
		t.Fatal(err)
	}
	changes, err := mine.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Four names the new journal knows and no file holds, and two files
	// it does not know.
	var tombstones, created int
	for _, c := range changes {
		if c.Source != agentmemory.SourceReconciled {
			t.Errorf("%s/%s: Source = %q", c.Entry.Scope, c.Entry.Name, c.Source)
		}
		if c.Entry.Deleted {
			tombstones++
		} else {
			created++
		}
	}
	if tombstones != 4 || created != 2 {
		t.Errorf("Reconcile after the journal was replaced = %d tombstones, %d creates; want 4 and 2", tombstones, created)
	}
	// The sequence continues the journal that is there, not the one the
	// cursor remembered.
	last := journalOf(t, mine)
	for i, c := range last {
		if c.Seq != uint64(i+1) {
			t.Fatalf("record %d has Seq %d", i, c.Seq)
		}
	}
	if len(last) != 4+6 {
		t.Errorf("journal = %d records, want the four it was replaced with and six more", len(last))
	}
}

func journalOf(t *testing.T, s *Store) []agentmemory.Change {
	t.Helper()
	var out []agentmemory.Change
	for c, err := range s.Journal(context.Background(), 0) {
		if err != nil {
			t.Fatalf("journal: %v", err)
		}
		out = append(out, c)
	}
	return out
}

// TestJournalDamage checks that a damaged line is reported and skipped
// and that a cut-off last line is ignored, by the reader and by the
// writer's sequence.
func TestJournalDamage(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for i := 0; i < 3; i++ {
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: fmt.Sprintf("n%d", i), Content: "c"}); err != nil {
			t.Fatal(err)
		}
	}
	data := readFile(t, s.journalPath())
	lines := strings.SplitAfter(data, "\n")
	lines[1] = "{not json\n"
	damaged := strings.Join(lines[:3], "") + `{"seq":4,"partial`
	if err := os.WriteFile(s.journalPath(), []byte(damaged), 0o644); err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	var errs []error
	for c, err := range s.Journal(ctx, 0) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		seqs = append(seqs, c.Seq)
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "journal line 2") {
		t.Errorf("errors = %v", errs)
	}
	if fmt.Sprint(seqs) != "[1 3]" {
		t.Errorf("seqs = %v, want [1 3]", seqs)
	}
	// The next write follows the last complete record.
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "after", Content: "c"}); err != nil {
		t.Fatal(err)
	}
	seq, err := s.lastSeq()
	if err != nil || seq != 4 {
		t.Errorf("lastSeq = %d, %v; want 4", seq, err)
	}
	// Reading stops on request.
	n := 0
	for range s.Journal(ctx, 0) {
		n++
		break
	}
	if n != 1 {
		t.Errorf("break did not stop the read")
	}
}

// TestLostUpdatesPastDamage is #46 over the reference store: a fork
// after a damaged line is reported, with the damage, whether the read
// starts at 0, where the damage hides the state the fork's chain runs
// through, or after the first record.
func TestLostUpdatesPastDamage(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	e := agentmemory.Entry{Scope: "user", Name: "profile", Content: "one"}
	if _, err := s.Put(ctx, e); err != nil {
		t.Fatal(err)
	}
	read := agentmemory.Hash("one")
	e.Content = "two"
	if _, err := s.Put(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.Content = "three"
	if _, err := s.Put(ctx, e, agentmemory.BasedOn(read)); err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(readFile(t, s.journalPath()), "\n")
	lines[1] = "{not json\n"
	if err := os.WriteFile(s.journalPath(), []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, after := range []uint64{0, 1} {
		lost, err := agentmemory.LostUpdates(ctx, s, after)
		if err == nil || !strings.Contains(err.Error(), "journal line 2") {
			t.Errorf("LostUpdates(after %d) error = %v, want the damaged line", after, err)
		}
		if len(lost) != 1 || lost[0].Change.Seq != 3 || lost[0].Change.Prev != read {
			t.Errorf("LostUpdates(after %d) = %+v, want the fork at 3", after, lost)
			continue
		}
		if wantBreak := after == 0; lost[0].Break != wantBreak || lost[0].AfterDamage != wantBreak {
			t.Errorf("LostUpdates(after %d): Break %v AfterDamage %v, want %v", after, lost[0].Break, lost[0].AfterDamage, wantBreak)
		}
	}
	if n, err := s.LastSeq(ctx); n != 3 || err != nil {
		t.Errorf("LastSeq = %d, %v; want 3", n, err)
	}
}

// TestNoLinks pins that the store reaches nothing through a link: a
// committed project/x.md pointing at a key outside the directory is not
// an entry, so it is never read, rendered or journaled, and a write to
// its name replaces the link rather than writing through it. A scope
// directory, the journal, the cursor, an index or the lock that is a
// link is refused or replaced, and what it points at is never changed.
func TestNoLinks(t *testing.T) {
	ctx := context.Background()
	const key = "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret\n"
	// outside makes a directory beside the store with a key in it and
	// returns the key's path, a.md's, and a check that neither changed.
	outsideDir := func(t *testing.T) (string, string, func(*testing.T)) {
		outside := t.TempDir()
		secret := filepath.Join(outside, "id_ed25519")
		for _, f := range []string{secret, filepath.Join(outside, "a.md")} {
			if err := os.WriteFile(f, []byte(key), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return outside, secret, func(t *testing.T) {
			t.Helper()
			for _, f := range []string{secret, filepath.Join(outside, "a.md")} {
				if got := readFile(t, f); got != key {
					t.Errorf("%s changed to %q", f, got)
				}
			}
			if es, _ := os.ReadDir(outside); len(es) != 2 {
				t.Errorf("the directory outside holds %d files, want 2", len(es))
			}
		}
	}
	symlink := func(t *testing.T, target, link string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	noSecret := func(t *testing.T, s *Store) {
		t.Helper()
		if data, err := os.ReadFile(s.journalPath()); err == nil && strings.Contains(string(data), "secret") {
			t.Errorf("the journal holds the key:\n%s", data)
		}
		block, _, err := agentmemory.Render(ctx, s, []agentmemory.Scope{"project", "evil"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(block, "secret") {
			t.Errorf("the block shows the key:\n%s", block)
		}
	}

	t.Run("entry file", func(t *testing.T) {
		_, secret, unchanged := outsideDir(t)
		s := open(t)
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "project", Name: "build", Content: "make check"}); err != nil {
			t.Fatal(err)
		}
		symlink(t, secret, filepath.Join(s.Dir(), "project", "x.md"))
		if _, err := s.Get(ctx, "project", "x"); !errors.Is(err, agentmemory.ErrNotFound) {
			t.Errorf("Get(project/x) = %v, want ErrNotFound", err)
		}
		if es, err := s.List(ctx, "project"); err != nil || len(es) != 1 {
			t.Errorf("List(project) = %+v, %v; want build alone", es, err)
		}
		if found, err := s.Search(ctx, []agentmemory.Scope{"project"}, "secret", 0); err != nil || len(found) != 0 {
			t.Errorf("Search finds %+v, %v", found, err)
		}
		if changes, err := s.Reconcile(ctx); err != nil || len(changes) != 0 {
			t.Errorf("Reconcile = %+v, %v; want nothing", changes, err)
		}
		noSecret(t, s)
		if _, err := s.Forget(ctx, "project", "x"); !errors.Is(err, agentmemory.ErrNotFound) {
			t.Errorf("Forget(project/x) = %v, want ErrNotFound", err)
		}
		// A write to the name replaces the link with an entry file.
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "project", Name: "x", Content: "mine"}); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Lstat(filepath.Join(s.Dir(), "project", "x.md")); err != nil || !info.Mode().IsRegular() {
			t.Errorf("project/x.md after the write: %v, %v", info, err)
		}
		noSecret(t, s)
		unchanged(t)
	})
	t.Run("scope directory", func(t *testing.T) {
		outside, _, unchanged := outsideDir(t)
		s := open(t)
		symlink(t, outside, filepath.Join(s.Dir(), "evil"))
		// A linked scope directory is refused out loud, not read as empty:
		// a dotfiles setup that links one in learns it is not followed.
		if es, err := s.List(ctx, "evil"); err == nil || len(es) != 0 {
			t.Errorf("List(evil) = %+v, %v; want an error", es, err)
		}
		if _, err := s.Get(ctx, "evil", "a"); err == nil || errors.Is(err, agentmemory.ErrNotFound) {
			t.Errorf("Get(evil/a) = %v, want an error other than not found", err)
		}
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "evil", Name: "b", Content: "through the link"}); err == nil {
			t.Error("a write through a linked scope directory was taken")
		}
		if changes, err := s.Reconcile(ctx); err == nil || len(changes) != 0 {
			t.Errorf("Reconcile = %+v, %v; want an error and nothing", changes, err)
		}
		if _, _, err := agentmemory.Render(ctx, s, []agentmemory.Scope{"evil"}); err == nil {
			t.Error("Render over a linked scope directory succeeded")
		}
		unchanged(t)
	})
	t.Run("scope directory replaced by a link", func(t *testing.T) {
		_, _, unchanged := outsideDir(t)
		s := open(t)
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "dots", Name: "a", Content: "kept"}); err != nil {
			t.Fatal(err)
		}
		moved := filepath.Join(t.TempDir(), "dots")
		if err := os.Rename(filepath.Join(s.Dir(), "dots"), moved); err != nil {
			t.Fatal(err)
		}
		symlink(t, moved, filepath.Join(s.Dir(), "dots"))
		before := readFile(t, s.journalPath())
		// The entries behind the link are not tombstoned in silence.
		if changes, err := s.Reconcile(ctx); err == nil || len(changes) != 0 {
			t.Errorf("Reconcile = %+v, %v; want an error and nothing", changes, err)
		}
		if after := readFile(t, s.journalPath()); after != before {
			t.Errorf("Reconcile journaled:\n%s", strings.TrimPrefix(after, before))
		}
		unchanged(t)
	})
	t.Run("hard links", func(t *testing.T) {
		_, secret, unchanged := outsideDir(t)
		s := open(t)
		hardlink := func(t *testing.T, target, link string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(target, link); err != nil {
				t.Skipf("no hard links here: %v", err)
			}
		}
		hardlink(t, secret, filepath.Join(s.Dir(), "project", "x.md"))
		if info, _ := os.Stat(secret); info != nil {
			if n, ok := linkCount(info); !ok || n < 2 {
				t.Skip("the platform does not report link counts")
			}
		}
		if _, err := s.Get(ctx, "project", "x"); !errors.Is(err, agentmemory.ErrNotFound) {
			t.Errorf("Get(project/x) through a hard link = %v, want ErrNotFound", err)
		}
		if es, _ := s.List(ctx, "project"); len(es) != 0 {
			t.Errorf("List(project) reads a hard link: %+v", es)
		}
		if changes, err := s.Reconcile(ctx); err != nil || len(changes) != 0 {
			t.Errorf("Reconcile = %+v, %v; want nothing", changes, err)
		}
		if err := os.Remove(filepath.Join(s.Dir(), "project", "x.md")); err != nil {
			t.Fatal(err)
		}
		os.Remove(s.journalPath())
		os.Remove(filepath.Join(s.Dir(), stateName))
		hardlink(t, secret, s.journalPath())
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "a", Content: "x"}); err == nil {
			t.Error("a write appended to a hard-linked journal")
		}
		unchanged(t)
	})
	t.Run("journal", func(t *testing.T) {
		_, secret, unchanged := outsideDir(t)
		s := open(t)
		symlink(t, secret, s.journalPath())
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "a", Content: "x"}); err == nil {
			t.Error("a write appended to a linked journal")
		}
		for _, err := range s.Journal(ctx, 0) {
			if err == nil {
				t.Error("a linked journal was read as records")
			}
		}
		if n, err := s.LastSeq(ctx); err == nil {
			t.Errorf("LastSeq over a linked journal = %d, nil", n)
		}
		unchanged(t)
	})
	t.Run("cursor, index and lock", func(t *testing.T) {
		outside, secret, unchanged := outsideDir(t)
		s := open(t)
		symlink(t, secret, filepath.Join(s.Dir(), stateName))
		symlink(t, filepath.Join(outside, "a.md"), filepath.Join(s.Dir(), "user", indexName))
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "a", Content: "x"}); err != nil {
			t.Fatalf("Put over a linked cursor and index: %v", err)
		}
		for _, f := range []string{filepath.Join(s.Dir(), stateName), filepath.Join(s.Dir(), "user", indexName)} {
			if info, err := os.Lstat(f); err != nil || !info.Mode().IsRegular() {
				t.Errorf("%s is not a file of the store's after the write: %v", f, err)
			}
		}
		unchanged(t)
		symlink(t, secret, s.lockPath())
		if _, err := s.LockHolder(); err == nil {
			t.Error("LockHolder read a linked lock")
		}
		unchanged(t)
	})
}

// TestDamagedTailDoesNotBlockWrites is the second torn write: a write
// cut off leaves a partial line, the next write terminates it and is
// itself cut off, and the journal ends with one damaged complete line
// and a partial one. The next write must follow the last record rather
// than refuse because the last complete line is not one, since nothing
// else repairs the journal and the refusal would hold for ever.
func TestDamagedTailDoesNotBlockWrites(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		tail string
	}{
		{"damaged line then partial", `{"seq":2,"partial` + "\n" + `{"seq":2,"ent`},
		{"damaged line", "{not json\n"},
		{"json that is not an object", "[1,2]\n"},
		{"two damaged lines", "garbage\n{\n"},
		{"an object without a seq", "{}\n"},
		{"a seq without an entry", `{"seq":7}` + "\n"},
		{"a seq with a null entry", `{"seq":5,"entry":null}` + "\n"},
		{"an entry without a hash", `{"seq":5,"entry":{"scope":"user","name":"x","content":"c"}}` + "\n"},
		{"an object with another member", `{"foo":1}` + "\n"},
		{"null", "null\n"},
		{"blank lines", "\n  \n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := open(t)
			if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "first", Content: "c"}); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(s.journalPath(), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tt.tail); err != nil {
				t.Fatal(err)
			}
			f.Close()
			c, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "second", Content: "c"})
			if err != nil {
				t.Fatalf("Put after a damaged tail: %v", err)
			}
			if c.Seq != 2 {
				t.Errorf("Seq = %d, want 2", c.Seq)
			}
			var seqs []uint64
			var errs int
			for c, err := range s.Journal(ctx, 0) {
				if err != nil {
					errs++
					continue
				}
				seqs = append(seqs, c.Seq)
			}
			if fmt.Sprint(seqs) != "[1 2]" {
				t.Errorf("seqs = %v, want [1 2]", seqs)
			}
			// Every damaged line is reported, the partial one included
			// once the write has terminated it; blank lines are not.
			wantErrs := 0
			for _, line := range strings.SplitAfter(tt.tail, "\n") {
				if strings.TrimSpace(line) != "" {
					wantErrs++
				}
			}
			if errs != wantErrs {
				t.Errorf("damaged lines reported = %d, want %d", errs, wantErrs)
			}
		})
	}
}

// TestUnstorableHandFileKeepsTheChain is a person writing an entry file
// the store cannot journal, empty, over the bound, or with metadata over
// its bound, which Reconcile and a write leave out of the journal. The
// agent's next write to the name, anchored in the file it read or not,
// and its tombstone must still chain to the journal's last record, not
// to the hash of a file no record holds, or LostUpdates reports a
// legitimate write as lost and a tombstone keeps content or metadata no
// record had.
func TestUnstorableHandFileKeepsTheChain(t *testing.T) {
	ctx := agentmemory.WithSession(context.Background(), "s")
	tests := []struct {
		name string
		hand func(content string) string // the file the person leaves
	}{
		{"empty", func(string) string { return "" }},
		{"over the bound", func(string) string { return strings.Repeat("x", agentmemory.DefaultMaxEntryBytes+1) }},
		{"metadata over its bound", func(content string) string {
			return "---\ndescription: " + strings.Repeat("x", agentmemory.MaxMetaBytes) + "\n---\n" + content
		}},
		// Storable content the journal still cannot take, because of the
		// metadata beside it: a write anchored in the file's hash must not
		// name a hash no record holds either.
		{"new content and metadata over its bound", func(content string) string {
			return "---\ndescription: " + strings.Repeat("x", agentmemory.MaxMetaBytes) + "\n---\n" + content + " edited"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := open(t)
			write := func(name, content string) {
				t.Helper()
				if err := os.WriteFile(s.entryPath("user", name), []byte(tt.hand(content)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// What the caller read: the file, through Get.
			read := func(name string) string {
				t.Helper()
				e, err := s.Get(ctx, "user", name)
				if err != nil {
					t.Fatal(err)
				}
				return e.Hash
			}
			want := func(c *agentmemory.Change, err error, seq uint64, base string) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				if c.Seq != seq || c.Prev != base || c.Replaced != base {
					t.Errorf("seq %d prev %s replaced %s; want %d and the journal's last hash %s", c.Seq, c.Prev, c.Replaced, seq, base)
				}
			}
			put := func(content string, opts ...agentmemory.PutOption) (*agentmemory.Change, error) {
				return s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "hand", Content: content}, opts...)
			}
			first, err := put("ok")
			if err != nil {
				t.Fatal(err)
			}
			write("hand", "ok")
			second, err := put("new")
			want(second, err, 2, first.Entry.Hash)
			write("hand", "new")
			third, err := put("third", agentmemory.IfHash(read("hand")))
			want(third, err, 3, second.Entry.Hash)
			write("hand", "third")
			fourth, err := put("fourth", agentmemory.BasedOn(read("hand")))
			want(fourth, err, 4, third.Entry.Hash)
			write("hand", "fourth")
			tomb, err := s.Forget(ctx, "user", "hand")
			want(tomb, err, 5, fourth.Entry.Hash)
			if !tomb.Entry.Deleted || tomb.Entry.Content != "fourth" || agentmemory.CheckEntry(tomb.Entry, s.max, nil) != nil {
				t.Errorf("tombstone = %+v; want the journal's last record, storable", tomb.Entry)
			}
			// A name the journal has never seen: the write is a create,
			// and the tombstone of such a file keeps what the file held.
			write("fresh", "")
			if c, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "fresh", Content: "x"}, agentmemory.IfHash(read("fresh"))); err != nil || c.Prev != "" || c.Replaced != "" {
				t.Errorf("Put over a never-journaled unstorable file = %+v, %v; want a create", c, err)
			}
			write("never", "")
			if c, err := s.Forget(ctx, "user", "never"); err != nil || c.Prev != "" || c.Replaced != "" || c.Entry.Hash != agentmemory.Hash(c.Entry.Content) {
				t.Errorf("Forget of a never-journaled unstorable file = %+v, %v", c, err)
			}
			// A name the journal last tombstoned, under an unstorable file
			// again: the tombstone is the file's, not the old tombstone's.
			write("hand", "")
			if c, err := s.Forget(ctx, "user", "hand"); err != nil || c.Prev != "" || c.Replaced != "" || c.Entry.Hash != agentmemory.Hash(c.Entry.Content) || c.Entry.Content == "fourth" {
				t.Errorf("Forget of an unstorable file over a tombstone = %+v, %v", c, err)
			}
			lost, err := agentmemory.LostUpdates(context.Background(), s, 0)
			if err != nil || len(lost) != 0 {
				t.Errorf("LostUpdates = %+v, %v; want none", lost, err)
			}
			// The chain holds along the journal.
			last := map[string]string{}
			for c, err := range s.Journal(context.Background(), 0) {
				if err != nil {
					t.Fatal(err)
				}
				k := key(c.Entry.Scope, c.Entry.Name)
				if c.Replaced != last[k] {
					t.Errorf("record %d: replaced %q, the chain holds %q", c.Seq, c.Replaced, last[k])
				}
				if c.Entry.Deleted {
					last[k] = ""
				} else {
					last[k] = c.Entry.Hash
				}
			}
		})
	}
}

// TestTailLines covers the backwards read over chunk boundaries.
func TestTailLines(t *testing.T) {
	long := strings.Repeat("x", 20000)
	tests := []struct {
		name string
		data string
		want []string // every complete line, last first
		stop int      // stop after this many lines; 0 for none
	}{
		{"empty", "", nil, 0},
		{"one line", "a\n", []string{"a"}, 0},
		{"two lines", "a\nb\n", []string{"b", "a"}, 0},
		{"partial tail", "a\nb\nc", []string{"b", "a"}, 0},
		{"no newline", "abc", nil, 0},
		{"empty first line", "\na\n", []string{"a", ""}, 0},
		{"long last", "a\n" + long + "\n", []string{long, "a"}, 0},
		{"long first", long + "\nb\n", []string{"b", long}, 0},
		{"long both", strings.Repeat("x", 9000) + "\n" + strings.Repeat("y", 9000) + "\n", []string{strings.Repeat("y", 9000), strings.Repeat("x", 9000)}, 0},
		{"long partial", "a\nb\n" + long, []string{"b", "a"}, 0},
		{"stops", "a\nb\nc\n", []string{"c"}, 1},
		{"stops across chunks", long + "\n" + long + "\nc\n", []string{"c", long}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "j")
			if err := os.WriteFile(path, []byte(tt.data), 0o644); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var got []string
			err = tailLines(f, func(line []byte) bool {
				got = append(got, string(line))
				return tt.stop == 0 || len(got) < tt.stop
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d lines, want %d", len(got), len(tt.want))
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("line %d = %q (%d bytes), want %d bytes", i, truncate(got[i]), len(got[i]), len(tt.want[i]))
				}
			}
		})
	}
}

func truncate(s string) string {
	if len(s) > 20 {
		return s[:20] + "…"
	}
	return s
}

func TestLock(t *testing.T) {
	ctx := context.Background()
	writeLock := func(t *testing.T, s *Store, info LockInfo) {
		t.Helper()
		data, _ := json.Marshal(info)
		if err := os.WriteFile(s.lockPath(), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	host, _ := os.Hostname()
	e := agentmemory.Entry{Scope: "user", Name: "a", Content: "x"}

	t.Run("dead holder is taken over", func(t *testing.T) {
		s := open(t, WithLockTimeout(50*time.Millisecond))
		// A PID this host will not have: the max on Linux is 4194304.
		writeLock(t, s, LockInfo{PID: 4194303 + 1<<20, Host: host, Since: time.Now()})
		if _, err := s.Put(ctx, e); err != nil {
			t.Fatalf("Put over a dead holder's lock: %v", err)
		}
		if h, _ := s.LockHolder(); h != nil {
			t.Errorf("lock left after the write: %+v", h)
		}
	})
	t.Run("live holder is named", func(t *testing.T) {
		s := open(t, WithLockTimeout(50*time.Millisecond))
		since := time.Now().UTC().Round(time.Second)
		writeLock(t, s, LockInfo{PID: os.Getpid(), Host: host, Since: since})
		start := time.Now()
		_, err := s.Put(ctx, e)
		if !errors.Is(err, ErrLocked) {
			t.Fatalf("Put under a live lock = %v, want ErrLocked", err)
		}
		if want := fmt.Sprintf("held by pid %d on %s since %s", os.Getpid(), host, since.Format(time.RFC3339)); !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name the holder %q", err, want)
		}
		if elapsed := time.Since(start); elapsed < 50*time.Millisecond || elapsed > 2*time.Second {
			t.Errorf("waited %v, want about the timeout", elapsed)
		}
		h, err := s.LockHolder()
		if err != nil || h == nil || h.PID != os.Getpid() {
			t.Errorf("LockHolder = %+v, %v", h, err)
		}
		if err := s.BreakLock(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, e); err != nil {
			t.Errorf("Put after BreakLock: %v", err)
		}
	})
	t.Run("another host is never stale", func(t *testing.T) {
		s := open(t, WithLockTimeout(20*time.Millisecond))
		writeLock(t, s, LockInfo{PID: 1, Host: "elsewhere", Since: time.Now()})
		if _, err := s.Put(ctx, e); !errors.Is(err, ErrLocked) {
			t.Errorf("Put under another host's lock = %v, want ErrLocked", err)
		}
	})
	t.Run("unreadable lock is waited for", func(t *testing.T) {
		s := open(t, WithLockTimeout(20*time.Millisecond))
		if err := os.WriteFile(s.lockPath(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := s.Put(ctx, e)
		if !errors.Is(err, ErrLocked) || !strings.Contains(err.Error(), "unreadable lock") {
			t.Errorf("Put under an empty lock = %v", err)
		}
	})
	t.Run("context bounds the wait", func(t *testing.T) {
		s := open(t, WithLockTimeout(time.Minute))
		writeLock(t, s, LockInfo{PID: os.Getpid(), Host: host, Since: time.Now()})
		ctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancel()
		if _, err := s.Put(ctx, e); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Put with a cancelled context = %v, want DeadlineExceeded", err)
		}
	})
	t.Run("free lock reports nil", func(t *testing.T) {
		s := open(t)
		if h, err := s.LockHolder(); h != nil || err != nil {
			t.Errorf("LockHolder = %+v, %v", h, err)
		}
		if err := s.BreakLock(); err != nil {
			t.Errorf("BreakLock on a free store: %v", err)
		}
	})
}

// TestTwoProcesses runs the shared-entry race from storetest across a
// process boundary: this process and a child, re-executed from the
// test binary, each write their own entries and append their facts to
// one shared entry through IfHash. The journal must be one contiguous
// chain and the shared entry must hold every fact from both.
func TestTwoProcesses(t *testing.T) {
	if os.Getenv("FILESTORE_CHILD") != "" {
		t.Skip("child process")
	}
	dir := filepath.Join(t.TempDir(), "memory")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "shared", Content: "facts:"}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestChildProcess$", "-test.v")
	cmd.Env = append(os.Environ(), "FILESTORE_CHILD=1", "FILESTORE_DIR="+dir)
	out, errCh := make([]byte, 0), make(chan error, 1)
	go func() {
		var err error
		out, err = cmd.CombinedOutput()
		errCh <- err
	}()
	if err := childWork(dir, "parent"); err != nil {
		t.Errorf("parent: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "PASS") {
		t.Fatalf("child did not pass:\n%s", out)
	}
	shared, err := s.Get(ctx, "user", "shared")
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"parent", "child"} {
		for i := 0; i < childWrites; i++ {
			if fact := fmt.Sprintf(" %s-%d", who, i); !strings.Contains(shared.Content, fact) {
				t.Errorf("shared entry lost %q", fact)
			}
			if _, err := s.Get(ctx, "user", fmt.Sprintf("%s-%d", who, i)); err != nil {
				t.Errorf("own entry: %v", err)
			}
		}
	}
	var n int
	last := map[string]string{}
	for c, err := range s.Journal(ctx, 0) {
		if err != nil {
			t.Fatal(err)
		}
		n++
		if c.Seq != uint64(n) {
			t.Errorf("record %d has Seq %d", n, c.Seq)
		}
		k := string(c.Entry.Scope) + "/" + c.Entry.Name
		if c.Prev != last[k] {
			t.Errorf("record %d (%s): Prev %q, want %q", n, k, c.Prev, last[k])
		}
		last[k] = c.Entry.Hash
	}
	if want := 1 + 2*childWrites*2; n != want {
		t.Errorf("journal has %d records, want %d", n, want)
	}
	if h, _ := s.LockHolder(); h != nil {
		t.Errorf("lock left behind: %+v", h)
	}
}

const childWrites = 12

// TestChildProcess is the other process of TestTwoProcesses. It runs
// only when re-executed with FILESTORE_CHILD set.
func TestChildProcess(t *testing.T) {
	dir := os.Getenv("FILESTORE_DIR")
	if os.Getenv("FILESTORE_CHILD") == "" || dir == "" {
		t.Skip("not a child process")
	}
	if err := childWork(dir, "child"); err != nil {
		t.Fatal(err)
	}
}

func childWork(dir, who string) error {
	s, err := Open(dir)
	if err != nil {
		return err
	}
	ctx := agentmemory.WithSession(context.Background(), who)
	for i := 0; i < childWrites; i++ {
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: fmt.Sprintf("%s-%d", who, i), Content: who}); err != nil {
			return err
		}
		fact := fmt.Sprintf(" %s-%d", who, i)
		for attempt := 0; ; attempt++ {
			cur, err := s.Get(ctx, "user", "shared")
			if err != nil {
				return err
			}
			next := *cur
			next.Content += fact
			_, err = s.Put(ctx, next, agentmemory.IfHash(cur.Hash))
			if err == nil {
				break
			}
			if !errors.Is(err, agentmemory.ErrConflict) || attempt == 500 {
				return err
			}
		}
	}
	return nil
}

func TestFrontmatterRoundTrip(t *testing.T) {
	tests := []agentmemory.Entry{
		{Name: "a", Content: "plain\n"},
		{Name: "b", Content: "no newline"},
		{Name: "c", Content: "---\nlooks like frontmatter\n---\nbody", Meta: map[string]string{"description": "with: colon", "z-key": "", "a-key": "first"}},
		{Name: "d", Content: "\n\nleading blank lines"},
		{Name: "e", Content: "süß ✓ 日本\n"},
	}
	for _, e := range tests {
		e.Updated = fixed
		d := decode(encode(e))
		if d.content != e.Content {
			t.Errorf("%s: content %q, want %q", e.Name, d.content, e.Content)
		}
		if !d.updated.Equal(fixed) {
			t.Errorf("%s: updated %v", e.Name, d.updated)
		}
		if len(d.meta) != len(e.Meta) {
			t.Errorf("%s: meta %v, want %v", e.Name, d.meta, e.Meta)
		}
		for k, v := range e.Meta {
			if d.meta[k] != v {
				t.Errorf("%s: meta[%s] = %q, want %q", e.Name, k, d.meta[k], v)
			}
		}
	}
}

// TestReadRacingAWrite holds reads to RFC 0001 §3.7: an entry live
// before and after a concurrent write is read in its old or its new
// state and never as absent. A writer saves one entry over and over
// while readers Get and List it; the rename that replaces the file can
// land between a reader's open and its check of the name, which the
// read must not take for a link swapped in (#54).
func TestReadRacingAWrite(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "hot", Content: "v0"}); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	type miss struct {
		op  string
		err error
	}
	misses := make(chan miss, 1024)
	report := func(m miss) {
		select {
		case misses <- m:
		default:
		}
	}
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.Get(ctx, "user", "hot"); err != nil {
				report(miss{"Get", err})
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			select {
			case <-stop:
				return
			default:
			}
			es, err := s.List(ctx, "user")
			if err != nil {
				report(miss{"List", err})
			} else if len(es) != 1 {
				report(miss{"List", fmt.Errorf("listed %d entries, want 1", len(es))})
			}
		}
	}()
	const writes = 200
	for i := 1; i <= writes; i++ {
		if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "hot", Content: fmt.Sprintf("v%d", i)}); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	<-done
	<-done
	close(misses)
	var n int
	for m := range misses {
		if n < 5 {
			t.Errorf("%s during a write: %v", m.op, m.err)
		}
		n++
	}
	if n > 0 {
		t.Errorf("%d reads missed a live entry during %d writes", n, writes)
	}
}

// TestReadReplacedOnEveryAttempt is the read whose every attempt a
// rename lands inside: openRegular gives up after its bound, and the
// read fails out loud rather than report the entry absent, which RFC
// 0001 §3.7 forbids for an entry live before and after the writes.
// The rename is injected between the open and the check, so the race
// is certain.
func TestReadReplacedOnEveryAttempt(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if _, err := s.Put(ctx, agentmemory.Entry{Scope: "user", Name: "hot", Content: "v0"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir(), "user", "hot.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var renames int
	afterOpen = func(name string) {
		if name != filepath.Join("user", "hot.md") {
			return
		}
		renames++
		tmp := filepath.Join(s.Dir(), "user", ".tmp-test")
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Error(err)
		}
	}
	defer func() { afterOpen = nil }()
	_, err = s.Get(ctx, "user", "hot")
	if err == nil || errors.Is(err, agentmemory.ErrNotFound) {
		t.Errorf("Get replaced on every attempt = %v, want an error that is not ErrNotFound", err)
	}
	if renames != openAttempts {
		t.Errorf("Get made %d attempts, want %d", renames, openAttempts)
	}
	if es, err := s.List(ctx, "user"); err == nil {
		t.Errorf("List replaced on every attempt = %d entries, nil error; want an error", len(es))
	}
	if _, _, err := agentmemory.Render(ctx, s, []agentmemory.Scope{"user"}); err == nil {
		t.Error("Render replaced on every attempt went through")
	}
	// One rename is retried past.
	renames = 0
	afterOpen = func(name string) {
		if name != filepath.Join("user", "hot.md") || renames > 0 {
			return
		}
		renames++
		tmp := filepath.Join(s.Dir(), "user", ".tmp-test")
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			t.Error(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Error(err)
		}
	}
	if e, err := s.Get(ctx, "user", "hot"); err != nil || e.Content != "v0" {
		t.Errorf("Get replaced once = %+v, %v", e, err)
	}
}

// The journal holds every entry's content, so it is as private as the
// entries: made so, and an older one made so at the next write.
func TestTheJournalIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no such permissions")
	}
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"made", "older"} {
		if _, err := s.Put(t.Context(), agentmemory.Entry{Scope: "user", Name: name, Content: "x"}); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{s.journalPath(), s.entryPath("user", name)} {
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Errorf("%s: %s is %04o, want 0600", name, filepath.Base(file), mode)
			}
		}
		if err := os.Chmod(s.journalPath(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
