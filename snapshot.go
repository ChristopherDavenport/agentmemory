package agentmemory

import "context"

// Access is what a model may do in a scope of a store that is served.
type Access string

const (
	// ReadWrite is every tool but memory_insert, which an archive adds.
	ReadWrite Access = "rw"
	// ReadOnly is memory_search and memory_read.
	ReadOnly Access = "ro"
	// AppendOnly is memory_insert beside the two that read: an entry is
	// added under a name of its own and never changed or removed.
	AppendOnly Access = "append"
)

// SnapshotURI is the MCP resource a served store gives its [Snapshot]
// under, as JSON.
const SnapshotURI = "memory://snapshot"

// Snapshot is a served store's scopes as a host reads them, to render the
// block it shows its model: the entries as [Store.List] returns them, whole,
// so that [Render] over them is [Render] over the store. A host renders it
// itself, since the block's budget, its place and its trust are the host's;
// what its budget leaves out is in its own [Manifest].
type Snapshot struct {
	// MaxEntryBytes is the store's, which each entry's heading shows.
	MaxEntryBytes int `json:"max_entry_bytes"`
	// Scopes are in the order the server was given them.
	Scopes []SnapshotScope `json:"scopes"`
}

// SnapshotScope is one scope of a [Snapshot].
type SnapshotScope struct {
	Scope  Scope  `json:"scope"`
	Access Access `json:"access"`
	// Archive says the scope is searched and not shown. Its entries are
	// left out of the snapshot, however many there are.
	Archive bool    `json:"archive,omitempty"`
	Entries []Entry `json:"entries,omitempty"`
}

// CallMetaKey is the _meta key of a call of a served memory tool under
// which the host says what a [CallMeta] holds.
const CallMetaKey = "io.github.christopherdavenport.agentmemory/call"

// CallMeta is what a host adds to a call of a served writer, which its
// model neither sees nor writes. In process the tools take both from the
// context and [WithRendered].
type CallMeta struct {
	// Session is the session the write is journaled under, [WithSession].
	Session string `json:"session,omitempty"`
	// Base is the hash of the entry the call names as the model was shown
	// it. A write of an entry that holds another is refused, [IfHash], and
	// the model told to read it again. "" is no condition: the model was
	// not shown the entry, or the host does not say.
	Base string `json:"base,omitempty"`
}

type callMetaKey struct{}

// WithCallMeta attaches m to the context of a served tool's call. A host
// whose MCP client sends what [CallMetaFrom] finds under [CallMetaKey] makes
// each call with its own.
func WithCallMeta(ctx context.Context, m CallMeta) context.Context {
	return context.WithValue(ctx, callMetaKey{}, m)
}

// CallMetaFrom returns what [WithCallMeta] attached, the zero value for
// nothing.
func CallMetaFrom(ctx context.Context) CallMeta {
	m, _ := ctx.Value(callMetaKey{}).(CallMeta)
	return m
}
