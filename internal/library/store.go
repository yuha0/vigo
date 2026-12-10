package library

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
)

// Sync states as stored; the names of corev1.SyncState without prefix.
const (
	stateInSync        = "IN_SYNC"
	statePendingUpload = "PENDING_UPLOAD"
	stateUploading     = "UPLOADING"
	statePendingDelete = "PENDING_DELETE"
	stateDeleting      = "DELETING"
	stateError         = "ERROR"
	stateTVOnly        = "TV_ONLY"
	stateLibraryOnly   = "LIBRARY_ONLY"
)

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func artworkID(hash string) string    { return "sha256:" + hash }
func tvArtworkID(cid string) string   { return "tv:" + cid }
func mtime(t time.Time) time.Time     { return t.UTC().Truncate(time.Microsecond) }
func isTVArtwork(id string) bool      { return strings.HasPrefix(id, "tv:") }
func hashOf(id string) (string, bool) { return strings.CutPrefix(id, "sha256:") }

// item is a file a scan of a file source has read.
type item struct {
	sourceID string
	path     string
	size     int64
	mtime    time.Time
	hash     string
}

func loadItems(ctx context.Context, q querier, sourceID string) (map[string]item, error) {
	rows, err := q.Query(ctx, `SELECT path, size, mtime, hash FROM source_items WHERE source_id = $1`, sourceID)
	if err != nil {
		return nil, err
	}
	out := map[string]item{}
	var it item
	_, err = pgx.ForEachRow(rows, []any{&it.path, &it.size, &it.mtime, &it.hash}, func() error {
		it.sourceID = sourceID
		out[it.path] = it
		return nil
	})
	return out, err
}

func upsertItem(ctx context.Context, q querier, it item) error {
	_, err := q.Exec(ctx, `
		INSERT INTO source_items (source_id, path, size, mtime, hash)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (source_id, path) DO UPDATE SET size = $3, mtime = $4, hash = $5`,
		it.sourceID, it.path, it.size, mtime(it.mtime), it.hash)
	return err
}

func setState(ctx context.Context, q querier, id, state, reason string) error {
	_, err := q.Exec(ctx, `UPDATE artworks SET sync_state = $2, sync_error = $3, updated_at = now() WHERE id = $1`, id, state, reason)
	return err
}

// settle recomputes the derived state of artworks from the facts: whether
// they are stored in vigo, wanted on the TV, on the TV, deleted. It sets the
// sync state, system tags and search text, and drops artworks that no
// longer exist anywhere. Every change to those facts ends in settle.
func settle(ctx context.Context, q querier, ids []string) error {
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if err := settleOne(ctx, q, id); err != nil {
			return fmt.Errorf("settle %s: %w", id, err)
		}
	}
	// Every artwork deleted is settled, so this closes the gap one leaves in
	// vigo slideshow.
	return compactVigoSlideshow(ctx, q)
}

// pendingState is base, or the in-flight or failed state of the same
// transfer when the artwork is already in it.
func pendingState(base, current, inFlight, reason string) (string, string) {
	if current == inFlight || current == stateError {
		return current, reason
	}
	return base, ""
}

func settleOne(ctx context.Context, q querier, id string) error {
	var (
		hash, contentID, contentType *string
		sourceID, state, syncError   string
		name, title                  string
		want, deleted, inSlideshow   bool
		width, height                int
		categories                   []string
	)
	err := q.QueryRow(ctx, `
		SELECT a.hash, a.tv_content_id, a.source_id, a.want_on_tv, a.deleted_at IS NOT NULL, a.sync_state, a.sync_error,
		       a.width, a.height, a.name, COALESCE(a.title, ''), t.content_type, COALESCE(t.category_ids, '{}'),
		       a.vigo_slideshow_position > 0
		FROM artworks a LEFT JOIN tv_items t ON t.content_id = a.tv_content_id AND t.gone_at IS NULL
		WHERE a.id = $1`, id).
		Scan(&hash, &contentID, &sourceID, &want, &deleted, &state, &syncError,
			&width, &height, &name, &title, &contentType, &categories, &inSlideshow)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	drop := func() error {
		_, err := q.Exec(ctx, `DELETE FROM artworks WHERE id = $1`, id)
		return err
	}

	f := facts{categories: categories, inVigoSlideshow: inSlideshow}
	if contentType != nil {
		f.contentType = *contentType
		f.onTV = true
	}
	cid := ""
	if contentID != nil {
		cid = *contentID
	}
	reason := syncError

	if hash == nil {
		if !f.onTV {
			return drop()
		}
		f.tvOnly = true
		var recorded bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tv_deletions WHERE content_id = $1)`, cid).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			state, reason = pendingState(statePendingDelete, state, stateDeleting, reason)
		} else {
			state, reason = stateTVOnly, ""
		}
	} else {
		f.width, f.height = width, height
		rows, err := q.Query(ctx, `SELECT path FROM source_items WHERE source_id = $1 AND hash = $2 ORDER BY path`, sourceID, *hash)
		if err != nil {
			return err
		}
		if f.paths, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		switch {
		case deleted && !f.onTV:
			return drop()
		case deleted, !want && f.onTV:
			state, reason = pendingState(statePendingDelete, state, stateDeleting, reason)
		case want && f.onTV:
			state, reason = stateInSync, ""
		case want:
			state, reason = pendingState(statePendingUpload, state, stateUploading, reason)
		default:
			state, reason = stateLibraryOnly, ""
		}
		if f.onTV && !deleted && want {
			// The content is wanted again after vigo queued its deletion.
			if _, err := q.Exec(ctx, `DELETE FROM tv_deletions WHERE content_id = $1`, cid); err != nil {
				return err
			}
		}
	}

	tags := systemTags(f)
	if _, err := q.Exec(ctx, `DELETE FROM artwork_tags WHERE artwork_id = $1 AND origin = 'system' AND tag <> ALL(COALESCE($2::text[], ARRAY[]::text[]))`, id, tags); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO artwork_tags (artwork_id, tag, origin) SELECT $1, unnest($2::text[]), 'system'
		ON CONFLICT (artwork_id, tag) DO NOTHING`, id, tags); err != nil {
		return err
	}
	rows, err := q.Query(ctx, `SELECT tag FROM artwork_tags WHERE artwork_id = $1 AND origin = 'user' ORDER BY tag`, id)
	if err != nil {
		return err
	}
	userTags, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `
		UPDATE artworks SET sync_state = $2, sync_error = $3, search_text = $4, updated_at = now()
		WHERE id = $1`,
		id, state, reason, searchText(name, title, append(tags, userTags...), cid))
	return err
}

const maxTitleLen = 120

// checkTitle validates and trims a title: at most 120 characters, no
// control characters. An empty result clears the title.
func checkTitle(t string) (string, error) {
	t = strings.TrimSpace(t)
	if utf8.RuneCountInString(t) > maxTitleLen {
		return "", errs.New(ErrInvalid, "titles are at most %d characters", maxTitleLen)
	}
	for _, r := range t {
		if r < 0x20 || r == 0x7f {
			return "", errs.New(ErrInvalid, "control character in title")
		}
	}
	return t, nil
}

// titleTaken reports whether another artwork has title as its title,
// ignoring case, or as its name.
func titleTaken(ctx context.Context, q querier, title, exceptID string) (bool, error) {
	var taken bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM artworks WHERE id <> $2 AND (lower(title) = lower($1) OR lower(name) = lower($1)))`,
		title, exceptID).Scan(&taken)
	return taken, err
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// imported is content about to become an artwork in vigo.
type imported struct {
	hash     string
	sourceID string
	title    string
	img      imageprep.Normalized
	tvSize   int64
}

// generatedName picks the artwork's name: UPLOAD- and the first 8 hex
// digits of its hash, or 16, or all 64 if those are taken by other content.
func generatedName(ctx context.Context, q querier, hash string) (string, error) {
	for _, n := range []int{8, 16, 64} {
		name := "UPLOAD-" + hash[:n]
		var taken bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artworks WHERE lower(name) = lower($1) OR lower(title) = lower($1))`, name).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return "", fmt.Errorf("no free name for %s", hash)
}

// insertArtwork stores imported content as a new artwork, or revives an
// artwork with the same content that was deleted but is still on the TV.
// It reports the artwork id and whether it already existed undeleted, in
// which case nothing changed. Callers hold importMu.
func insertArtwork(ctx context.Context, tx pgx.Tx, im imported) (id string, existed bool, err error) {
	id = artworkID(im.hash)
	var deleted *time.Time
	err = tx.QueryRow(ctx, `SELECT deleted_at FROM artworks WHERE id = $1`, id).Scan(&deleted)
	switch {
	case err == nil && deleted == nil:
		return id, true, nil
	case err == nil:
		if _, err := tx.Exec(ctx, `
			UPDATE artworks SET deleted_at = NULL, source_id = $2, title = $3, want_on_tv = false,
			       width = $4, height = $5, size_bytes = $6, tv_size_bytes = $7, sync_error = '', added_at = now()
			WHERE id = $1`, id, im.sourceID, nullable(im.title), im.img.Width, im.img.Height, len(im.img.Data), im.tvSize); err != nil {
			return "", false, err
		}
	case errors.Is(err, pgx.ErrNoRows):
		name, err := generatedName(ctx, tx, im.hash)
		if err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO artworks (id, hash, source_id, name, title, sync_state, width, height, size_bytes, tv_size_bytes)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			id, im.hash, im.sourceID, name, nullable(im.title), stateLibraryOnly,
			im.img.Width, im.img.Height, len(im.img.Data), im.tvSize); err != nil {
			return "", false, err
		}
	default:
		return "", false, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO artwork_images (artwork_id, format, data) VALUES ($1, $2, $3)
		ON CONFLICT (artwork_id) DO UPDATE SET format = $2, data = $3`, id, im.img.Format, im.img.Data); err != nil {
		return "", false, err
	}
	return id, false, settle(ctx, tx, []string{id})
}

// storedImage returns an artwork's stored image.
func storedImage(ctx context.Context, q querier, id string) ([]byte, error) {
	var data []byte
	err := q.QueryRow(ctx, `SELECT data FROM artwork_images WHERE artwork_id = $1`, id).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.New(ErrNotFound, "%s has no stored image", id)
	}
	return data, err
}
