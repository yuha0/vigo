package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/source"
)

// The staging area (docs/design.md "Import") holds browser uploads until
// ImportStaged stores them or they are discarded. It is scratch space on a
// directory every replica reaches, so it outlives a change of leader. Each
// staged photo is kept as received, with its metadata and a preview made
// when it is staged, so the title screen never decodes the full image:
// staged photos older than stagingMaxAge are deleted, and when the
// filesystem is full the oldest ones not staged in the last
// stagingEvictMinAge make room. The database never refers to it.

const (
	stagingMaxAge      = 7 * 24 * time.Hour
	stagingEvictMinAge = time.Hour
	stagingCleanup     = time.Hour
	stagedImageExt     = ".img"
	stagedMetaExt      = ".json"
	stagedPreviewExt   = ".preview.jpg"
)

var stagingIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type staging struct {
	dir string
	// write stores a file atomically; writeAtomic unless a test replaces it.
	write func(file string, data []byte) error
}

// stagedMeta is what is known about a staged photo, stored next to it.
type stagedMeta struct {
	SHA256 string `json:"sha256"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Size   int64  `json:"size"`
}

func (s *staging) path(id, ext string) (string, error) {
	if !stagingIDPattern.MatchString(id) {
		return "", errs.New(ErrNotFound, "no staged photo %q", id)
	}
	return filepath.Join(s.dir, id+ext), nil
}

// expire removes staged files older than maxAge and reports how many.
func (s *staging) expire(maxAge time.Duration) (int, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil || time.Since(fi.ModTime()) < maxAge {
			continue
		}
		if os.RemoveAll(filepath.Join(s.dir, e.Name())) == nil {
			n++
		}
	}
	return n, nil
}

func (s *staging) put(data, preview []byte, m stagedMeta) (string, error) {
	var b [16]byte
	rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	meta, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", fmt.Errorf("staging: %w", err)
	}
	// The metadata is written last: a photo without it is not staged.
	for _, f := range []struct {
		ext  string
		data []byte
	}{{stagedImageExt, data}, {stagedPreviewExt, preview}, {stagedMetaExt, meta}} {
		if err := s.writeRoom(filepath.Join(s.dir, id+f.ext), f.data); err != nil {
			s.remove(id)
			return "", err
		}
	}
	return id, nil
}

// writeRoom writes a file, making room for it while the filesystem is
// full: the oldest staged photos go first, sparing those staged in the
// last stagingEvictMinAge, which may still be on someone's screen.
func (s *staging) writeRoom(file string, data []byte) error {
	write := s.write
	if write == nil {
		write = writeAtomic
	}
	for {
		err := write(file, data)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.ENOSPC) && !errors.Is(err, syscall.EDQUOT) {
			return fmt.Errorf("staging: %w", err)
		}
		if !s.evict(int64(len(data)), stagingEvictMinAge) {
			return errs.New(ErrFull, "the staging area is full; save or discard the photos waiting there and try again")
		}
	}
}

// evict removes the oldest staged photos, and leftovers of interrupted
// writes, last changed more than minAge ago, until at least need bytes are
// freed. It reports whether it removed anything.
func (s *staging) evict(need int64, minAge time.Duration) bool {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return false
	}
	type group struct {
		key   string
		files []string
		size  int64
		mtime time.Time
	}
	byKey := map[string]*group{}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		// A staged photo's files share its id; anything else stands alone.
		key := e.Name()
		if id, _, ok := strings.Cut(key, "."); ok && stagingIDPattern.MatchString(id) {
			key = id
		}
		g := byKey[key]
		if g == nil {
			g = &group{key: key}
			byKey[key] = g
		}
		g.files = append(g.files, filepath.Join(s.dir, e.Name()))
		g.size += fi.Size()
		if fi.ModTime().After(g.mtime) {
			g.mtime = fi.ModTime()
		}
	}
	groups := make([]*group, 0, len(byKey))
	for _, g := range byKey {
		if time.Since(g.mtime) >= minAge {
			groups = append(groups, g)
		}
	}
	slices.SortFunc(groups, func(a, b *group) int { return a.mtime.Compare(b.mtime) })
	var freed int64
	removed := false
	for _, g := range groups {
		if removed && freed >= need {
			break
		}
		for _, f := range g.files {
			if os.RemoveAll(f) == nil {
				removed = true
			}
		}
		freed += g.size
	}
	return removed
}

func (s *staging) get(id string) ([]byte, stagedMeta, error) {
	var m stagedMeta
	mp, err := s.path(id, stagedMetaExt)
	if err != nil {
		return nil, m, err
	}
	raw, err := os.ReadFile(mp)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, m, errs.New(ErrNotFound, "no staged photo %s; it may have expired", id)
	}
	if err != nil {
		return nil, m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, m, err
	}
	ip, _ := s.path(id, stagedImageExt)
	data, err := os.ReadFile(ip)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, m, errs.New(ErrNotFound, "no staged photo %s; it may have expired", id)
	}
	return data, m, err
}

// openPreview returns the preview file of a photo whose metadata is
// written, or an error matching fs.ErrNotExist if it has no preview yet.
func (s *staging) openPreview(id string) (*os.File, error) {
	mp, err := s.path(id, stagedMetaExt)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(mp); errors.Is(err, fs.ErrNotExist) {
		return nil, errs.New(ErrNotFound, "no staged photo %s; it may have expired", id)
	}
	pp, _ := s.path(id, stagedPreviewExt)
	return os.Open(pp)
}

func (s *staging) remove(id string) {
	for _, ext := range []string{stagedMetaExt, stagedImageExt, stagedPreviewExt} {
		if p, err := s.path(id, ext); err == nil {
			os.Remove(p)
		}
	}
}

func (l *Library) stagingLoop(ctx context.Context) {
	t := time.NewTicker(stagingCleanup)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n, err := l.staging.expire(stagingMaxAge)
		if err != nil {
			l.log.Warn("clean the staging area", "err", err)
		} else if n > 0 {
			l.log.Info("removed expired staged files", "count", n)
		}
	}
}

// existingArtwork returns the artwork storing content with this hash, or
// nil.
func (l *Library) existingArtwork(ctx context.Context, hash string) (*corev1.LibraryArtwork, error) {
	var id string
	err := l.pool.QueryRow(ctx, `SELECT id FROM artworks WHERE hash = $1 AND deleted_at IS NULL`, hash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return l.Get(ctx, id)
}

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CheckImports returns the artworks storing any of the given hashes.
func (l *Library) CheckImports(ctx context.Context, hashes []string) (map[string]*corev1.LibraryArtwork, error) {
	if len(hashes) > maxBatch {
		return nil, errs.New(ErrInvalid, "at most %d hashes per request", maxBatch)
	}
	out := map[string]*corev1.LibraryArtwork{}
	for _, h := range hashes {
		h = strings.ToLower(h)
		if !sha256Pattern.MatchString(h) {
			return nil, errs.New(ErrInvalid, "%q is not a hex SHA-256", h)
		}
		a, err := l.existingArtwork(ctx, h)
		if err != nil {
			return nil, err
		}
		if a != nil {
			out[h] = a
		}
	}
	return out, nil
}

// Stage puts a browser upload in the staging area. sha256 must be the hex
// hash of data. Content vigo already stores is not staged: the result
// names the existing artwork.
func (l *Library) Stage(ctx context.Context, data []byte, sha string) (*corev1.StagedPhoto, error) {
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	hash := hashHex(data)
	if !strings.EqualFold(sha, hash) {
		return nil, errs.New(ErrInvalid, "the file's SHA-256 is %s, not %s; it may have been changed in transit", hash, sha)
	}
	if len(data) > maxFileBytes {
		return nil, errs.New(ErrInvalid, "the file is larger than %d bytes", maxFileBytes)
	}
	w, h, _, err := imageprep.Probe(data)
	if err != nil {
		return nil, errs.New(ErrInvalid, "only JPEG and PNG files are accepted")
	}
	out := &corev1.StagedPhoto{Sha256: hash, Width: int32(w), Height: int32(h), SizeBytes: int64(len(data))}
	if out.Existing, err = l.existingArtwork(ctx, hash); err != nil || out.Existing != nil {
		return out, err
	}
	// The preview is made now, while the upload is in memory anyway, and
	// one at a time: a batch of uploads never decodes photos side by side.
	preview, err := l.scaled(ctx, data, previewSize, previewQuality)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, errs.Wrap(ErrInvalid, err)
	}
	if out.StagingId, err = l.staging.put(data, preview, stagedMeta{SHA256: hash, Width: w, Height: h, Size: int64(len(data))}); err != nil {
		return nil, err
	}
	return out, nil
}

// StagedPreview opens the preview of a staged photo: an upright JPEG with
// its long side at most 2048 pixels, made when it was staged. A photo
// staged without one, by an older vigo-core, gets it now. The caller
// closes the file.
func (l *Library) StagedPreview(ctx context.Context, id string) (*os.File, error) {
	f, err := l.staging.openPreview(id)
	if !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	pp, _ := l.staging.path(id, stagedPreviewExt)
	_, err, _ = l.media.Do(pp, func() (any, error) {
		data, _, err := l.staging.get(id)
		if err != nil {
			return nil, err
		}
		out, err := l.scaled(context.WithoutCancel(ctx), data, previewSize, previewQuality)
		if err != nil {
			return nil, err
		}
		return nil, l.staging.writeRoom(pp, out)
	})
	if err != nil {
		return nil, err
	}
	return l.staging.openPreview(id)
}

// StagedConflictError fails ImportStaged when titles are in use or repeated;
// nothing was imported.
type StagedConflictError struct {
	StagingIDs []string
}

func (e *StagedConflictError) Error() string {
	if len(e.StagingIDs) == 1 {
		return "a title is already in use; choose another"
	}
	return fmt.Sprintf("%d titles are already in use or repeated; choose others", len(e.StagingIDs))
}

func (e *StagedConflictError) Unwrap() error { return ErrExists }

// StagedResult is the outcome of importing one staged photo.
type StagedResult struct {
	Artwork *corev1.LibraryArtwork
	Err     error
}

// ImportStaged imports staged photos into the upload source. Titles are
// checked first, all of them: any clash fails the whole call with a
// *StagedConflictError and imports nothing. Then each photo is imported on
// its own; results[i] is the outcome for items[i].
func (l *Library) ImportStaged(ctx context.Context, items []*corev1.ImportStagedItem) ([]StagedResult, error) {
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	switch {
	case len(items) == 0:
		return nil, errs.New(ErrInvalid, "items is required")
	case len(items) > maxBatch:
		return nil, errs.New(ErrInvalid, "at most %d items per request", maxBatch)
	}
	titles := make([]string, len(items))
	var conflicts []string
	used := map[string]bool{}
	for i, it := range items {
		t, err := checkTitle(it.Title)
		if err != nil {
			return nil, err
		}
		titles[i] = t
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		taken, err := titleTaken(ctx, l.pool, t, "")
		if err != nil {
			return nil, err
		}
		if used[key] || taken {
			conflicts = append(conflicts, it.StagingId)
		}
		used[key] = true
	}
	if len(conflicts) > 0 {
		return nil, &StagedConflictError{StagingIDs: conflicts}
	}
	out := make([]StagedResult, len(items))
	var added []string
	for i, it := range items {
		a, err := l.importStaged(ctx, it, titles[i])
		out[i] = StagedResult{Artwork: a, Err: err}
		if err == nil {
			added = append(added, a.Id)
		}
	}
	l.changed(added, []string{source.Upload})
	return out, nil
}

func (l *Library) importStaged(ctx context.Context, it *corev1.ImportStagedItem, title string) (*corev1.LibraryArtwork, error) {
	data, meta, err := l.staging.get(it.StagingId)
	if err != nil {
		return nil, err
	}
	if hashHex(data) != meta.SHA256 {
		return nil, errs.New(ErrInvalid, "staged photo %s is damaged; upload it again", it.StagingId)
	}
	img := data
	if r := it.Crop; r != nil {
		rect := image.Rect(int(r.X), int(r.Y), int(r.X+r.Width), int(r.Y+r.Height))
		if img, err = imageprep.Crop(data, rect); err != nil {
			return nil, errs.Wrap(ErrInvalid, err)
		}
	}
	im, thumb, err := l.prepareImport(img, meta.SHA256, source.Upload, title)
	if err != nil {
		return nil, errs.Wrap(ErrInvalid, err)
	}
	id, existed, err := l.store(ctx, im, thumb)
	if err != nil {
		return nil, err
	}
	l.staging.remove(it.StagingId)
	if existed {
		l.log.Info("staged photo was already in the library", "artwork", id)
	} else {
		l.log.Info("imported upload", "artwork", id)
	}
	return l.Get(ctx, id)
}

// DiscardStaged removes staged photos. Unknown ids are ignored: they may
// have expired.
func (l *Library) DiscardStaged(ids []string) error {
	if len(ids) > maxBatch {
		return errs.New(ErrInvalid, "at most %d ids per request", maxBatch)
	}
	for _, id := range ids {
		if stagingIDPattern.MatchString(id) {
			l.staging.remove(id)
		}
	}
	return nil
}
