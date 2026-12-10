// Package source defines stores of image files that vigo imports from
// (docs/design.md "Sources"). A source has an identity and capabilities,
// each its own interface: Scanner and Reader. vigo never writes to a source.
package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/yuha0/vigo/internal/errs"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	ErrNotFound    = errors.New("source: file not found")
	ErrInvalidPath = errors.New("source: invalid path")
)

// Built-in source ids. ArtStore is configured with --source like file
// sources; Upload and TV are always on.
const (
	ArtStore = "art-store"
	Upload   = "upload"
	TV       = "tv"
)

// Entry is one image file. Path is relative to the source root and
// "/"-separated.
type Entry struct {
	Path    string
	Size    int64
	ModTime time.Time
}

type Source interface {
	ID() string
	// Kind is the URL scheme, e.g. "file".
	Kind() string
	// Display is shown to people and never contains secrets.
	Display() string
}

// Scanner lists every image file. An unreadable or missing root, or any
// unreadable directory, is an error: a partial listing would look like
// deletions.
type Scanner interface {
	Scan(ctx context.Context) ([]Entry, error)
}

type Reader interface {
	Open(ctx context.Context, path string) (io.ReadCloser, error)
}

// IsImage reports whether a file name has a JPEG or PNG extension.
func IsImage(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png":
		return true
	}
	return false
}

// CleanPath validates a relative, "/"-separated path: no absolute paths, no
// "..", no hidden components, no backslashes or control characters. An
// empty result means the root.
func CleanPath(p string) (string, error) {
	if strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") {
		return "", errs.New(ErrInvalidPath, "path %q is not allowed", p)
	}
	var parts []string
	for _, c := range strings.Split(p, "/") {
		switch {
		case c == "" || c == ".":
			continue
		case c == ".." || strings.HasPrefix(c, "."):
			return "", errs.New(ErrInvalidPath, "path %q is not allowed", p)
		}
		for _, r := range c {
			if r < 0x20 || r == 0x7f {
				return "", errs.New(ErrInvalidPath, "path %q is not allowed", p)
			}
		}
		parts = append(parts, c)
	}
	return strings.Join(parts, "/"), nil
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// reservedIDs are the built-in sources and the enable suffix values.
var reservedIDs = []string{ArtStore, Upload, TV, "true", "false"}

// ID returns the id query parameter of u, else "h" and a short hash of the
// URL with that parameter removed. The id appears in tags and the cache
// layout, so it must stay stable.
func ID(u *url.URL) (string, error) {
	if id := u.Query().Get("id"); id != "" {
		if !idPattern.MatchString(id) || slices.Contains(reservedIDs, id) {
			return "", fmt.Errorf("source: invalid id %q: lowercase letters, digits and dashes; not %v", id, reservedIDs)
		}
		return id, nil
	}
	n := *u
	q := n.Query()
	q.Del("id")
	n.RawQuery = q.Encode()
	n.Scheme = strings.ToLower(n.Scheme)
	if n.Path != "" {
		n.Path = path.Clean(n.Path)
	}
	if n.Opaque != "" {
		n.Opaque = path.Clean(n.Opaque)
	}
	sum := sha256.Sum256([]byte(n.String()))
	return "h" + hex.EncodeToString(sum[:])[:10], nil
}

// Opener creates a source of one URL scheme.
type Opener func(u *url.URL, id string) (Source, error)

var openers = map[string]Opener{}

// Register makes a scheme available to Parse. Implementations call it from
// init.
func Register(scheme string, o Opener) { openers[scheme] = o }

func Parse(raw string) (Source, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	o, ok := openers[strings.ToLower(u.Scheme)]
	if !ok {
		return nil, fmt.Errorf("source: unsupported scheme %q in %q", u.Scheme, raw)
	}
	id, err := ID(u)
	if err != nil {
		return nil, err
	}
	return o(u, id)
}

// ParseFlag splits a --source value, "<spec>[=true|false]", into the spec
// and whether the source is enabled (true when the suffix is absent).
func ParseFlag(v string) (spec string, enabled bool, err error) {
	spec, enabled = v, true
	for _, suffix := range []string{"=true", "=false"} {
		if s, ok := strings.CutSuffix(v, suffix); ok {
			spec, enabled = s, suffix == "=true"
			break
		}
	}
	if spec == "" {
		return "", false, fmt.Errorf("source: empty source in %q", v)
	}
	return spec, enabled, nil
}

// Registry holds the configured sources in flag order: the enabled file
// sources, and whether the Art Store is enabled.
type Registry struct {
	list     []Source
	byID     map[string]Source
	disabled []string
	artStore bool
}

// NewRegistry parses --source values. The Art Store is enabled unless a
// value disables it; naming a source twice is an error.
func NewRegistry(flags []string) (*Registry, error) {
	r := &Registry{byID: map[string]Source{}, artStore: true}
	seen := map[string]bool{}
	for _, raw := range flags {
		spec, enabled, err := ParseFlag(raw)
		if err != nil {
			return nil, err
		}
		if spec == ArtStore {
			if seen[ArtStore] {
				return nil, fmt.Errorf("source: %s given twice", ArtStore)
			}
			seen[ArtStore] = true
			r.artStore = enabled
			continue
		}
		s, err := Parse(spec)
		if err != nil {
			return nil, err
		}
		if seen[s.ID()] {
			return nil, fmt.Errorf("source: duplicate id %q; set ?id= to tell them apart", s.ID())
		}
		seen[s.ID()] = true
		if !enabled {
			r.disabled = append(r.disabled, s.ID())
			continue
		}
		r.list = append(r.list, s)
		r.byID[s.ID()] = s
	}
	return r, nil
}

// All returns the enabled file sources.
func (r *Registry) All() []Source { return slices.Clone(r.list) }

func (r *Registry) Get(id string) (Source, bool) {
	s, ok := r.byID[id]
	return s, ok
}

// ArtStoreEnabled reports whether the Art Store is listed.
func (r *Registry) ArtStoreEnabled() bool { return r.artStore }

// Disabled returns the ids of file sources configured as disabled.
func (r *Registry) Disabled() []string { return slices.Clone(r.disabled) }

// EnabledIDs returns the ids of every source whose artworks are listed:
// the built-in ones that are on, and the enabled file sources.
func (r *Registry) EnabledIDs() []string {
	ids := []string{Upload, TV}
	if r.artStore {
		ids = append(ids, ArtStore)
	}
	for _, s := range r.list {
		ids = append(ids, s.ID())
	}
	return ids
}
