package library

import (
	"github.com/yuha0/vigo/internal/errs"
	"math"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// facts are what an artwork's system tags derive from.
type facts struct {
	tvOnly bool
	// contentType is the TV's content_type of the TV copy, if any.
	contentType string
	categories  []string
	onTV        bool
	// paths are where a file-source artwork's content was seen in its
	// source.
	paths []string
	// inVigoSlideshow: the artwork is in vigo's slideshow.
	inVigoSlideshow bool
	// Upright dimensions of the stored image; unknown (0) for TV-only
	// artworks, whose reported dimensions are unreliable (swapped for
	// uploads, docs/tv-api.md §5).
	width, height int
}

const (
	targetW = 3840
	targetH = 2160
)

func lowResolution(w, h int) bool { return w < targetW || h < targetH }

// offAspect reports more than 1% deviation from 16:9.
func offAspect(w, h int) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	return math.Abs(float64(w)/float64(h)/(16.0/9.0)-1) > 0.01
}

// systemTags derives the system tags of docs/design.md "Tags".
func systemTags(f facts) []string {
	var tags []string
	add := func(t string) {
		if !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	for _, p := range f.paths {
		if dir := path.Dir(p); dir != "." {
			add("folder/" + dir)
		}
	}
	if f.onTV {
		add("status/on-tv")
		for _, c := range f.categories {
			if c != "" {
				add("tv-category/" + c)
			}
		}
	}
	if f.inVigoSlideshow {
		add(tagVigoSlideshow)
	}
	if !f.tvOnly && f.width > 0 && f.height > 0 {
		if lowResolution(f.width, f.height) {
			add("issue/low-resolution")
		}
		if offAspect(f.width, f.height) {
			add("issue/aspect-ratio")
		}
	}
	slices.Sort(tags)
	return tags
}

// searchText is what the substring search runs over: the name, title, tags
// and the TV content id.
func searchText(name, title string, tags []string, contentID string) string {
	parts := []string{name}
	if title != "" {
		parts = append(parts, title)
	}
	parts = append(parts, tags...)
	if contentID != "" {
		parts = append(parts, contentID)
	}
	return strings.ToLower(strings.Join(parts, " "))
}

const maxTagLen = 64

// checkUserTag validates a user tag: no "/" (that is the system namespace),
// no control characters, at most 64 characters.
func checkUserTag(t string) (string, error) {
	t = strings.TrimSpace(t)
	switch {
	case t == "":
		return "", errs.New(ErrInvalid, "tags cannot be empty")
	case strings.Contains(t, "/"):
		return "", errs.New(ErrInvalid, "%q contains \"/\"; tags with a namespace are system tags", t)
	case utf8.RuneCountInString(t) > maxTagLen:
		return "", errs.New(ErrInvalid, "tag longer than %d characters", maxTagLen)
	}
	for _, r := range t {
		if r < 0x20 || r == 0x7f {
			return "", errs.New(ErrInvalid, "control character in tag")
		}
	}
	return t, nil
}
