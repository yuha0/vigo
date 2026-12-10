package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/source"
)

// maxFileBytes bounds what vigo reads from a source or accepts as an
// upload.
const maxFileBytes = 256 << 20

var errTVUnavailable = errors.New("the TV is unavailable")

// readFile reads a source file and returns it with its hash.
func readFile(ctx context.Context, src source.Source, p string) ([]byte, string, error) {
	rd, ok := src.(source.Reader)
	if !ok {
		return nil, "", errs.New(ErrUnsupported, "source %s cannot be read", src.ID())
	}
	rc, err := rd.Open(ctx, p)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxFileBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxFileBytes {
		return nil, "", fmt.Errorf("%s is larger than %d bytes", p, maxFileBytes)
	}
	return data, hashHex(data), nil
}

func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// prepareImport turns received bytes into what an import stores: the
// normalized image, its thumbnail and the size of its TV upload. It is the
// slow part of an import and runs without locks.
func (l *Library) prepareImport(data []byte, hash, sourceID, title string) (imported, []byte, error) {
	img, err := imageprep.Normalize(data, l.o.MaxStoredWidth, l.o.MaxStoredHeight)
	if err != nil {
		return imported{}, nil, err
	}
	tvImage, err := l.o.PrepareTV(bytes.NewReader(img.Data), imageprep.FitPad)
	if err != nil {
		return imported{}, nil, err
	}
	thumb, err := renderThumb(img.Data)
	if err != nil {
		return imported{}, nil, err
	}
	return imported{hash: hash, sourceID: sourceID, title: title, img: img, tvSize: int64(len(tvImage))}, thumb, nil
}

// store imports prepared content. existed reports content vigo already had,
// which is left unchanged. A title in use fails with ErrExists.
func (l *Library) store(ctx context.Context, im imported, thumb []byte) (id string, existed bool, err error) {
	l.importMu.Lock()
	defer l.importMu.Unlock()
	err = pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		if im.title != "" {
			taken, err := titleTaken(ctx, tx, im.title, artworkID(im.hash))
			if err != nil {
				return err
			}
			if taken {
				return errs.New(ErrExists, "the title %q is in use", im.title)
			}
		}
		id, existed, err = insertArtwork(ctx, tx, im)
		return err
	})
	if err != nil {
		return "", false, err
	}
	if !existed {
		if _, err := l.storeThumbOK(ctx, id, thumb); err != nil {
			l.log.Error("store thumbnail", "artwork", id, "err", err)
		}
		l.o.Metrics.ThumbnailJobs.WithLabelValues("source", thumbOK).Inc()
	}
	return id, existed, nil
}

// exists reports whether vigo stores content with this hash, not deleted.
func exists(ctx context.Context, q querier, hash string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artworks WHERE hash = $1 AND deleted_at IS NULL)`, hash).Scan(&ok)
	return ok, err
}

// pass imports one file source: new content is imported once, nothing is
// ever deleted or changed in vigo because of the source.
func (l *Library) pass(ctx context.Context, src source.Source) {
	sid := src.ID()
	l.setSyncing(sid, true)
	defer l.setSyncing(sid, false)
	start := time.Now()
	defer func() { l.o.Metrics.SourceSyncDuration.WithLabelValues(sid).Observe(time.Since(start).Seconds()) }()

	if err := l.scan(ctx, src); err != nil {
		l.passFailed(ctx, sid, err)
		return
	}
	if _, err := l.pool.Exec(ctx, `UPDATE sources SET last_synced_at = now(), last_error = '' WHERE id = $1`, sid); err != nil {
		l.log.Error("record source sync", "source", sid, "err", err)
	}
	l.changed(nil, []string{sid})
}

func (l *Library) passFailed(ctx context.Context, sid string, err error) {
	if ctx.Err() != nil {
		return
	}
	l.log.Error("source import failed", "source", sid, "err", err)
	l.o.Metrics.SourceSyncErrors.WithLabelValues(sid).Inc()
	l.pool.Exec(context.WithoutCancel(ctx), `UPDATE sources SET last_error = $2 WHERE id = $1`, sid, err.Error())
	l.changed(nil, []string{sid})
}

// scan reads the source and imports content it has not seen before. A file
// is imported when its content is new to the source and to vigo: a file
// whose artwork was deleted in vigo is not imported again while it is
// unchanged, and a duplicate of anything vigo has is skipped. A failed scan
// changes nothing: an unreadable source is an error, never an empty one.
func (l *Library) scan(ctx context.Context, src source.Source) error {
	sid := src.ID()
	scanner, ok := src.(source.Scanner)
	if !ok {
		return errs.New(ErrUnsupported, "source %s cannot be listed", sid)
	}
	entries, err := scanner.Scan(ctx)
	if err != nil {
		return err
	}
	prev, err := loadItems(ctx, l.pool, sid)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, it := range prev {
		seen[it.hash] = true
	}
	next := map[string]item{}
	var unreadable []string
	var changed []string
	for _, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.ModTime = mtime(e.ModTime)
		p, known := prev[e.Path]
		if known && p.size == e.Size && p.mtime.Equal(e.ModTime) {
			next[e.Path] = p
			continue
		}
		// A file being written by something else can be empty or cut short
		// for a moment. Skip it and keep what is known; a later pass sees the
		// finished file.
		keep := func() {
			if known {
				next[e.Path] = p
			}
		}
		if e.Size == 0 {
			l.log.Info("skipping empty source file until a later pass", "source", sid, "path", e.Path)
			keep()
			continue
		}
		data, hash, err := readFile(ctx, src, e.Path)
		if err != nil {
			unreadable = append(unreadable, e.Path)
			l.log.Warn("skipping unreadable source file", "source", sid, "path", e.Path, "err", err)
			keep()
			continue
		}
		it := item{sourceID: sid, path: e.Path, size: e.Size, mtime: e.ModTime, hash: hash}
		have, err := exists(ctx, l.pool, hash)
		if err != nil {
			return err
		}
		if !seen[hash] && !have {
			im, thumb, err := l.prepareImport(data, hash, sid, "")
			if errors.Is(err, imageprep.ErrUnsupported) {
				l.log.Info("skipping undecodable source file until a later pass", "source", sid, "path", e.Path)
				keep()
				continue
			}
			if err != nil {
				unreadable = append(unreadable, e.Path)
				l.log.Warn("skipping source file that cannot be imported", "source", sid, "path", e.Path, "err", err)
				keep()
				continue
			}
			id, existed, err := l.store(ctx, im, thumb)
			if err != nil {
				return err
			}
			if !existed {
				l.log.Info("imported source file", "source", sid, "path", e.Path, "artwork", id)
				changed = append(changed, id)
			}
		}
		seen[hash] = true
		next[e.Path] = it
	}

	err = pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		paths := slices.Collect(maps.Keys(next))
		if _, err := tx.Exec(ctx, `DELETE FROM source_items WHERE source_id = $1 AND path <> ALL(COALESCE($2::text[], ARRAY[]::text[]))`, sid, paths); err != nil {
			return err
		}
		var touched []string
		for _, it := range next {
			if p, ok := prev[it.path]; ok && p == it {
				continue
			}
			if err := upsertItem(ctx, tx, it); err != nil {
				return err
			}
			touched = append(touched, artworkID(it.hash))
		}
		for _, it := range prev {
			if n, ok := next[it.path]; !ok || n.hash != it.hash {
				touched = append(touched, artworkID(it.hash))
			}
		}
		// Folder tags follow the paths the source has the content at.
		rows, err := tx.Query(ctx, `SELECT id FROM artworks WHERE id = ANY($1) AND source_id = $2`, touched, sid)
		if err != nil {
			return err
		}
		ours, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		changed = append(changed, ours...)
		return settle(ctx, tx, ours)
	})
	if err != nil {
		return err
	}
	l.changed(changed, nil)
	if len(unreadable) > 0 {
		return fmt.Errorf("%d files could not be read, e.g. %s", len(unreadable), unreadable[0])
	}
	return nil
}
