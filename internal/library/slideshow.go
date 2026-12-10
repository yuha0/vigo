package library

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
)

// Slideshow membership and favourites (docs/design.md "Slideshows").
// artworks.vigo_slideshow_position is the only record of vigo slideshow's
// artworks; the TV is the only record of its Favourites, mirrored in
// tv_items.category_ids.

const (
	tagVigoSlideshow = "slideshow/vigo"
	// favouritesCategory is the TV's Favourites category.
	favouritesCategory = "MY-C0004"
)

// SetVigoSlideshowMembership adds artworks to the end of vigo's slideshow or
// removes them, closing the gap. errs[i] is the outcome for ids[i].
func (l *Library) SetVigoSlideshowMembership(ctx context.Context, ids []string, included bool) ([]error, error) {
	if err := checkBatch(ids); err != nil {
		return nil, err
	}
	out := make([]error, len(ids))
	var affected []string
	for i, id := range ids {
		err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			// An artwork already in keeps its place.
			q := `UPDATE artworks SET vigo_slideshow_position = 0 WHERE id = $1`
			if included {
				q = `UPDATE artworks SET vigo_slideshow_position = CASE WHEN vigo_slideshow_position > 0 THEN vigo_slideshow_position
					ELSE (SELECT COALESCE(max(vigo_slideshow_position), 0) + 1 FROM artworks) END
					WHERE id = $1`
			}
			tag, err := tx.Exec(ctx, q, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errs.New(ErrNotFound, "no artwork %s", id)
			}
			return settle(ctx, tx, []string{id})
		})
		if err != nil {
			out[i] = err
			continue
		}
		affected = append(affected, id)
	}
	l.changed(affected, nil)
	return out, nil
}

// ListVigoSlideshow returns vigo slideshow's artworks in play order.
func (l *Library) ListVigoSlideshow(ctx context.Context) ([]*corev1.LibraryArtwork, error) {
	rows, err := l.pool.Query(ctx, "SELECT "+artworkColumns+" "+artworkFrom+
		" WHERE a.vigo_slideshow_position > 0 ORDER BY a.vigo_slideshow_position")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	arts := []*corev1.LibraryArtwork{}
	for rows.Next() {
		a, _, err := scanArtwork(rows)
		if err != nil {
			return nil, err
		}
		arts = append(arts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return arts, l.decorate(ctx, arts)
}

// SaveVigoSlideshow makes ids vigo slideshow's artworks, in that order, in
// one step. expected are the artworks, in order, the caller started from: if
// the slideshow is no longer that, e.g. one was deleted meanwhile, nothing is
// saved and the error is ErrConflict.
func (l *Library) SaveVigoSlideshow(ctx context.Context, ids, expected []string) ([]*corev1.LibraryArtwork, error) {
	if len(ids) > maxBatch {
		return nil, errs.New(ErrInvalid, "at most %d artworks", maxBatch)
	}
	if len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(ids) {
		return nil, errs.New(ErrInvalid, "an artwork is listed twice")
	}
	var affected []string
	err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM artworks WHERE vigo_slideshow_position > 0 ORDER BY vigo_slideshow_position FOR UPDATE`)
		if err != nil {
			return err
		}
		current, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if !slices.Equal(current, expected) {
			return errs.New(ErrConflict, "vigo slideshow changed since it was loaded; reload it and try again")
		}
		var found int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM artworks WHERE id = ANY($1)`, ids).Scan(&found); err != nil {
			return err
		}
		if found != len(ids) {
			return errs.New(ErrConflict, "an artwork in the list no longer exists; reload it and try again")
		}
		if _, err := tx.Exec(ctx, `
			UPDATE artworks a SET vigo_slideshow_position = COALESCE(n.pos, 0)
			FROM artworks b LEFT JOIN unnest($1::text[]) WITH ORDINALITY AS n(id, pos) ON n.id = b.id
			WHERE a.id = b.id AND (b.vigo_slideshow_position > 0 OR n.id IS NOT NULL)`, ids); err != nil {
			return err
		}
		affected = append(slices.Clone(current), ids...)
		return settle(ctx, tx, affected)
	})
	if err != nil {
		return nil, err
	}
	l.changed(affected, nil)
	return l.ListVigoSlideshow(ctx)
}

// compactVigoSlideshow renumbers vigo slideshow 1..n when an artwork has
// left it, keeping the order.
func compactVigoSlideshow(ctx context.Context, q querier) error {
	_, err := q.Exec(ctx, `
		UPDATE artworks a SET vigo_slideshow_position = r.n
		FROM (SELECT id, row_number() OVER (ORDER BY vigo_slideshow_position) AS n
		      FROM artworks WHERE vigo_slideshow_position > 0) r
		WHERE a.id = r.id AND a.vigo_slideshow_position <> r.n`)
	return err
}

// SlideshowContentIDs implements tv.Playlist: the content ids of vigo's
// slideshow artworks that are on the TV, in play order.
func (l *Library) SlideshowContentIDs(ctx context.Context) ([]string, error) {
	rows, err := l.pool.Query(ctx, `
		SELECT a.tv_content_id FROM artworks a
		JOIN tv_items t ON t.content_id = a.tv_content_id AND t.gone_at IS NULL
		WHERE a.vigo_slideshow_position > 0 AND a.sync_state NOT IN ($1, $2)
		ORDER BY a.vigo_slideshow_position`, statePendingDelete, stateDeleting)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SetFavourite adds artworks to the TV's Favourites or removes them. The TV
// decides which it takes; its answer is each id's outcome. errs[i] is the
// outcome for ids[i].
func (l *Library) SetFavourite(ctx context.Context, ids []string, favourite bool) ([]error, error) {
	if err := checkBatch(ids); err != nil {
		return nil, err
	}
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	out := make([]error, len(ids))
	for i, id := range ids {
		a, err := l.Get(ctx, id)
		if err != nil {
			out[i] = err
			continue
		}
		if a.TvContentId == "" {
			out[i] = errs.New(ErrInvalid, "%s is not on the TV", id)
			continue
		}
		if out[i] = l.o.TV.SetFavourite(ctx, a.TvContentId, favourite); out[i] == nil {
			l.mirrorFavourite(ctx, a.Id, a.TvContentId, favourite)
		}
	}
	return out, nil
}

// mirrorFavourite records a change the TV accepted, so the artwork shows it
// at once; the next listing, which SetFavourite asks for, confirms it.
func (l *Library) mirrorFavourite(ctx context.Context, id, contentID string, favourite bool) {
	l.mirrorMu.Lock()
	defer l.mirrorMu.Unlock()
	err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE tv_items SET category_ids = CASE WHEN $2 THEN array_append(array_remove(category_ids, $3), $3)
				ELSE array_remove(category_ids, $3) END
			WHERE content_id = $1 AND gone_at IS NULL`, contentID, favourite, favouritesCategory); err != nil {
			return err
		}
		return settle(ctx, tx, []string{id})
	})
	if err != nil {
		l.log.Warn("record a Favourites change", "id", id, "err", err)
		return
	}
	l.changed([]string{id}, nil)
}

// TVContentChanged implements tv.LibraryHook.
func (l *Library) TVContentChanged() { signal(l.mirrorKick) }
