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
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/source"
)

// The staging area (docs/design.md "Import") holds browser uploads until
// ImportStaged stores them or they are discarded. It is scratch space on a
// directory every replica reaches: the leader empties it when it starts,
// and staged photos older than stagingMaxAge are deleted. The database
// never refers to it.

const (
	stagingMaxAge   = 7 * 24 * time.Hour
	stagingCleanup  = time.Hour
	stagedImageExt  = ".img"
	stagedMetaExt   = ".json"
	stagedPreviewEx = ".preview.jpg"
)

var stagingIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type staging struct {
	dir string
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

// empty removes everything staged.
func (s *staging) empty() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("staging: %w", err)
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("staging: %w", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
			return fmt.Errorf("staging: %w", err)
		}
	}
	return nil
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

func (s *staging) put(data []byte, m stagedMeta) (string, error) {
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
	// The image is written first: a photo without its metadata is not
	// staged.
	if err := writeAtomic(filepath.Join(s.dir, id+stagedImageExt), data); err != nil {
		return "", fmt.Errorf("staging: %w", err)
	}
	if err := writeAtomic(filepath.Join(s.dir, id+stagedMetaExt), meta); err != nil {
		return "", fmt.Errorf("staging: %w", err)
	}
	return id, nil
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

func (s *staging) remove(id string) {
	for _, ext := range []string{stagedMetaExt, stagedImageExt, stagedPreviewEx} {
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
	if out.StagingId, err = l.staging.put(data, stagedMeta{SHA256: hash, Width: w, Height: h, Size: int64(len(data))}); err != nil {
		return nil, err
	}
	return out, nil
}

// StagedPreview returns an upright JPEG of a staged photo with its long
// side at most 2048 pixels.
func (l *Library) StagedPreview(ctx context.Context, id string) ([]byte, string, error) {
	pp, err := l.staging.path(id, stagedPreviewEx)
	if err != nil {
		return nil, "", err
	}
	etag := `"staged-` + id[:16] + `"`
	if b, err := os.ReadFile(pp); err == nil {
		return b, etag, nil
	}
	v, err, _ := l.media.Do(pp, func() (any, error) {
		data, _, err := l.staging.get(id)
		if err != nil {
			return nil, err
		}
		out, err := imageprep.Scaled(data, previewSize, previewSize, previewQuality)
		if err != nil {
			return nil, err
		}
		if err := writeAtomic(pp, out); err != nil {
			l.log.Warn("cache staged preview", "id", id, "err", err)
		}
		return out, nil
	})
	if err != nil {
		return nil, "", err
	}
	return v.([]byte), etag, nil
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
