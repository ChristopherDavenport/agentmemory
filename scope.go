package agentmemory

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// ProjectScope is the scope of one project in a store that holds several:
// "project-", base in lower-case kebab form, a hyphen and the first eight
// hexadecimal digits of key's SHA-256. base is for a person who reads the
// store, and key is what tells one project from another, so every program
// that gives a project the same two has the same memory of it.
//
// The convention for a directory of this machine is its base name and its
// absolute path: ProjectScope(filepath.Base(dir), dir).
func ProjectScope(base, key string) Scope {
	var b strings.Builder
	b.WriteString("project-")
	for _, r := range strings.ToLower(base) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
		// Short of [MaxNameBytes] by the digits and [ArchiveScope]'s suffix.
		if b.Len() >= 40 {
			break
		}
	}
	if !strings.HasSuffix(b.String(), "-") {
		b.WriteByte('-')
	}
	sum := sha256.Sum256([]byte(key))
	b.WriteString(hex.EncodeToString(sum[:4]))
	return Scope(b.String())
}

// ArchiveScope is the archive beside scope, the scope's name and
// "-archive": what is worth finding again and not worth reading every turn.
// See [WithArchive].
func ArchiveScope(scope Scope) Scope { return scope + "-archive" }
