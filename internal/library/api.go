package library

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/source"
)

const (
	defaultPageSize = 100
	maxPageSize     = 500
)

const artworkColumns = `a.id, a.tv_content_id, COALESCE(t.content_type, ''),
	a.width, a.height, a.size_bytes, a.sync_state, a.sync_error, a.updated_at, a.added_at, a.vigo_slideshow_position,
	a.source_id, a.name, COALESCE(a.title, ''), a.want_on_tv, t.content_id IS NOT NULL,
	CASE WHEN a.hash IS NULL THEN 0 ELSE COALESCE(u.bytes, a.tv_size_bytes) END, a.deleted_at IS NOT NULL`

const artworkFrom = `FROM artworks a
	LEFT JOIN tv_items t ON t.content_id = a.tv_content_id AND t.gone_at IS NULL
	LEFT JOIN uploads u ON u.content_id = a.tv_content_id`

func scanArtwork(row pgx.Row) (*corev1.LibraryArtwork, time.Time, error) {
	var (
		a       corev1.LibraryArtwork
		cid     *string
		ctype   string
		state   string
		updated time.Time
		added   time.Time
	)
	if err := row.Scan(&a.Id, &cid, &ctype, &a.Width, &a.Height, &a.SizeBytes, &state, &a.SyncError, &updated, &added, &a.VigoSlideshowPosition,
		&a.SourceId, &a.Name, &a.Title, &a.WantOnTv, &a.OnTv, &a.TvSizeBytes, &a.Deleted); err != nil {
		return nil, time.Time{}, err
	}
	if cid != nil {
		a.TvContentId = *cid
	}
	a.DisplayName = a.Name
	if a.Title != "" {
		a.DisplayName = a.Title
	}
	a.ContentType = corev1.ContentType(corev1.ContentType_value["CONTENT_TYPE_"+strings.ToUpper(ctype)])
	a.SyncState = corev1.SyncState(corev1.SyncState_value["SYNC_STATE_"+state])
	a.UpdatedAt = timestamppb.New(updated)
	return &a, added, nil
}

// query lists artworks with tail (WHERE and ORDER BY, over artworkFrom),
// decorated.
func (l *Library) query(ctx context.Context, tail string, args ...any) ([]*corev1.LibraryArtwork, error) {
	rows, err := l.pool.Query(ctx, "SELECT "+artworkColumns+" "+artworkFrom+tail, args...)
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

// decorate fills in tags and, for file-source artworks, the paths the
// source has the content at.
func (l *Library) decorate(ctx context.Context, arts []*corev1.LibraryArtwork) error {
	if len(arts) == 0 {
		return nil
	}
	byID := map[string]*corev1.LibraryArtwork{}
	ids := make([]string, len(arts))
	for i, a := range arts {
		byID[a.Id] = a
		ids[i] = a.Id
	}
	rows, err := l.pool.Query(ctx, `SELECT artwork_id, tag, origin FROM artwork_tags WHERE artwork_id = ANY($1) ORDER BY origin, tag`, ids)
	if err != nil {
		return err
	}
	var id, tag, origin string
	if _, err := pgx.ForEachRow(rows, []any{&id, &tag, &origin}, func() error {
		o := corev1.TagOrigin_TAG_ORIGIN_SYSTEM
		if origin == "user" {
			o = corev1.TagOrigin_TAG_ORIGIN_USER
		}
		byID[id].Tags = append(byID[id].Tags, &corev1.Tag{Name: tag, Origin: o})
		return nil
	}); err != nil {
		return err
	}
	rows, err = l.pool.Query(ctx, `
		SELECT a.id, s.source_id, s.path FROM artworks a
		JOIN source_items s ON s.hash = a.hash AND s.source_id = a.source_id
		WHERE a.id = ANY($1) ORDER BY s.path`, ids)
	if err != nil {
		return err
	}
	var sid, p string
	_, err = pgx.ForEachRow(rows, []any{&id, &sid, &p}, func() error {
		byID[id].Sources = append(byID[id].Sources, &corev1.SourceRef{SourceId: sid, Path: p})
		return nil
	})
	return err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

type pageToken struct {
	added time.Time
	id    string
}

func encodeToken(t pageToken) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(t.added.UnixMicro(), 10) + "|" + t.id))
}

func decodeToken(s string) (pageToken, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return pageToken{}, errs.New(ErrInvalid, "page_token is invalid")
	}
	us, id, ok := strings.Cut(string(b), "|")
	n, err := strconv.ParseInt(us, 10, 64)
	if !ok || err != nil || id == "" {
		return pageToken{}, errs.New(ErrInvalid, "page_token is invalid")
	}
	return pageToken{added: time.UnixMicro(n), id: id}, nil
}

// beingDeleted matches artworks deleted in vigo and TV-only uploads being
// deleted from the TV.
const beingDeleted = `(a.deleted_at IS NOT NULL OR (a.hash IS NULL AND a.sync_state IN ('PENDING_DELETE', 'DELETING')))`

// sourceFilter restricts to the enabled sources, or to one of them. A
// disabled or unknown source matches nothing.
func (l *Library) sourceFilter(sourceID string, arg func(any) string) string {
	enabled := l.enabledSources()
	if sourceID == "" {
		return "a.source_id = ANY(" + arg(enabled) + ")"
	}
	if !slices.Contains(enabled, sourceID) {
		return "false"
	}
	return "a.source_id = " + arg(sourceID)
}

// List returns artworks newest first, filtered by source, tags (a tag
// ending in "/" matches as a prefix) and a case-insensitive substring query.
func (l *Library) List(ctx context.Context, req *corev1.ListArtworksRequest) (*corev1.ListArtworksResponse, error) {
	var (
		where []string
		args  []any
	)
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where = append(where, l.sourceFilter(req.SourceId, arg))
	if !req.IncludeDeleting {
		where = append(where, "NOT "+beingDeleted)
	}
	switch req.Origin {
	case corev1.ArtworkOrigin_ARTWORK_ORIGIN_SOURCES:
		where = append(where, "a.hash IS NOT NULL")
	case corev1.ArtworkOrigin_ARTWORK_ORIGIN_TV_ONLY:
		where = append(where, "a.hash IS NULL")
	}
	for _, tag := range req.Tags {
		if tag == "" {
			continue
		}
		if strings.HasSuffix(tag, "/") {
			where = append(where, "EXISTS (SELECT 1 FROM artwork_tags g WHERE g.artwork_id = a.id AND g.tag LIKE "+arg(escapeLike(tag)+"%")+")")
		} else {
			where = append(where, "EXISTS (SELECT 1 FROM artwork_tags g WHERE g.artwork_id = a.id AND g.tag = "+arg(tag)+")")
		}
	}
	if q := strings.TrimSpace(req.Query); q != "" {
		where = append(where, "a.search_text LIKE "+arg("%"+escapeLike(strings.ToLower(q))+"%"))
	}
	filter := " WHERE " + strings.Join(where, " AND ")
	var total int32
	if err := l.pool.QueryRow(ctx, "SELECT count(*) FROM artworks a"+filter, args...).Scan(&total); err != nil {
		return nil, err
	}

	size := int(req.PageSize)
	if size <= 0 {
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	page := filter
	if req.PageToken != "" {
		tok, err := decodeToken(req.PageToken)
		if err != nil {
			return nil, err
		}
		page += fmt.Sprintf(" AND (a.added_at < %s OR (a.added_at = %s AND a.id > %s))", arg(tok.added), arg(tok.added), arg(tok.id))
	}
	rows, err := l.pool.Query(ctx, "SELECT "+artworkColumns+" "+artworkFrom+page+
		" ORDER BY a.added_at DESC, a.id ASC LIMIT "+arg(size+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var arts []*corev1.LibraryArtwork
	var added []time.Time
	for rows.Next() {
		a, t, err := scanArtwork(rows)
		if err != nil {
			return nil, err
		}
		arts, added = append(arts, a), append(added, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	resp := &corev1.ListArtworksResponse{Total: total}
	if len(arts) > size {
		arts = arts[:size]
		resp.NextPageToken = encodeToken(pageToken{added: added[size-1], id: arts[size-1].Id})
	}
	if err := l.decorate(ctx, arts); err != nil {
		return nil, err
	}
	resp.Artworks = arts
	return resp, nil
}

func (l *Library) Get(ctx context.Context, id string) (*corev1.LibraryArtwork, error) {
	a, _, err := scanArtwork(l.pool.QueryRow(ctx, "SELECT "+artworkColumns+" "+artworkFrom+" WHERE a.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.New(ErrNotFound, "no artwork %s", id)
	}
	if err != nil {
		return nil, err
	}
	if err := l.decorate(ctx, []*corev1.LibraryArtwork{a}); err != nil {
		return nil, err
	}
	return a, nil
}

// ListTags counts tags over listed artworks that are not being deleted, of
// one source or every enabled one.
func (l *Library) ListTags(ctx context.Context, prefix, sourceID string) ([]*corev1.TagCount, error) {
	args := []any{escapeLike(prefix) + "%"}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	rows, err := l.pool.Query(ctx, `
		SELECT g.tag, g.origin, count(*) FROM artwork_tags g JOIN artworks a ON a.id = g.artwork_id
		WHERE NOT `+beingDeleted+` AND g.tag LIKE $1 AND `+l.sourceFilter(sourceID, arg)+`
		GROUP BY g.tag, g.origin ORDER BY g.tag`, args...)
	if err != nil {
		return nil, err
	}
	var out []*corev1.TagCount
	var tag, origin string
	var n int32
	_, err = pgx.ForEachRow(rows, []any{&tag, &origin, &n}, func() error {
		o := corev1.TagOrigin_TAG_ORIGIN_SYSTEM
		if origin == "user" {
			o = corev1.TagOrigin_TAG_ORIGIN_USER
		}
		out = append(out, &corev1.TagCount{Tag: &corev1.Tag{Name: tag, Origin: o}, Count: n})
		return nil
	})
	return out, err
}

func (l *Library) UpdateTags(ctx context.Context, id string, add, remove []string) (*corev1.LibraryArtwork, error) {
	var adds, removes []string
	for _, t := range add {
		c, err := checkUserTag(t)
		if err != nil {
			return nil, err
		}
		adds = append(adds, c)
	}
	for _, t := range remove {
		c, err := checkUserTag(t)
		if err != nil {
			return nil, err
		}
		removes = append(removes, c)
	}
	err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artworks WHERE id = $1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errs.New(ErrNotFound, "no artwork %s", id)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM artwork_tags WHERE artwork_id = $1 AND origin = 'user' AND tag = ANY($2)`, id, removes); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO artwork_tags (artwork_id, tag, origin) SELECT $1, unnest($2::text[]), 'user'
			ON CONFLICT (artwork_id, tag) DO NOTHING`, id, adds); err != nil {
			return err
		}
		return settle(ctx, tx, []string{id})
	})
	if err != nil {
		return nil, err
	}
	l.changed([]string{id}, nil)
	return l.Get(ctx, id)
}

// SetTitle sets or clears the title of an artwork in vigo.
func (l *Library) SetTitle(ctx context.Context, id, title string) (*corev1.LibraryArtwork, error) {
	title, err := checkTitle(title)
	if err != nil {
		return nil, err
	}
	l.importMu.Lock()
	err = pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		var hash *string
		var deleted bool
		err := tx.QueryRow(ctx, `SELECT hash, deleted_at IS NOT NULL FROM artworks WHERE id = $1 FOR UPDATE`, id).Scan(&hash, &deleted)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || (err == nil && deleted):
			return errs.New(ErrNotFound, "no artwork %s", id)
		case err != nil:
			return err
		case hash == nil:
			return errs.New(ErrUnsupported, "%s is on the TV only; only artworks stored in vigo have titles", id)
		}
		if title != "" {
			taken, err := titleTaken(ctx, tx, title, id)
			if err != nil {
				return err
			}
			if taken {
				return errs.New(ErrExists, "the title %q is in use", title)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE artworks SET title = $2 WHERE id = $1`, id, nullable(title)); err != nil {
			return err
		}
		return settle(ctx, tx, []string{id})
	})
	l.importMu.Unlock()
	if err != nil {
		return nil, err
	}
	l.changed([]string{id}, nil)
	return l.Get(ctx, id)
}

func (l *Library) requireRunning() error {
	if !l.isRunning() {
		return ErrNotRunning
	}
	return nil
}

// Delete deletes an artwork from vigo; the next TV sync deletes its TV
// copy. A TV-only artwork is deleted from the TV directly, only if it is an
// upload.
func (l *Library) Delete(ctx context.Context, id string) (*corev1.LibraryArtwork, error) {
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	a, err := l.deleteOne(ctx, id, false)
	if err != nil {
		return nil, err
	}
	l.changed([]string{id}, nil)
	return a, nil
}

// DeleteMany deletes several artworks, each as Delete would, except that
// TV-only uploads are recorded for deletion instead of being sent one by
// one: the TV side of the whole batch then happens in one request.
// errs[i] is the outcome for ids[i].
func (l *Library) DeleteMany(ctx context.Context, ids []string) ([]error, error) {
	if err := checkBatch(ids); err != nil {
		return nil, err
	}
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	out := make([]error, len(ids))
	var affected []string
	tvOnly := false
	for i, id := range ids {
		if _, err := l.deleteOne(ctx, id, true); err != nil {
			out[i] = err
			continue
		}
		affected = append(affected, id)
		tvOnly = tvOnly || isTVArtwork(id)
	}
	if len(affected) > 0 {
		l.changed(affected, nil)
	}
	if tvOnly {
		signal(l.deleteKick)
	}
	return out, nil
}

// markDeleted deletes an artwork in vigo: its image goes at once, and the
// row stays, being deleted, until its TV copy is gone.
func markDeleted(ctx context.Context, q querier, id string) error {
	if _, err := q.Exec(ctx, `
		UPDATE artworks SET deleted_at = COALESCE(deleted_at, now()), want_on_tv = false, title = NULL, vigo_slideshow_position = 0
		WHERE id = $1`, id); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `DELETE FROM artwork_images WHERE artwork_id = $1`, id)
	return err
}

// deleteOne deletes one artwork and settles it; it does not announce the
// change. With deferTV a TV-only upload is recorded for deletion by the
// next deletion pass; otherwise it is deleted now.
func (l *Library) deleteOne(ctx context.Context, id string, deferTV bool) (*corev1.LibraryArtwork, error) {
	a, err := l.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if isTVArtwork(id) {
		if a.ContentType != corev1.ContentType_CONTENT_TYPE_MOBILE {
			return nil, errs.New(ErrInvalid, "only uploads can be deleted from the TV")
		}
		if deferTV {
			if _, err := l.pool.Exec(ctx, `INSERT INTO tv_deletions (content_id, artwork_id) VALUES ($1, $2) ON CONFLICT (content_id) DO NOTHING`, a.TvContentId, id); err != nil {
				return nil, err
			}
			if err := settle(ctx, l.pool, []string{id}); err != nil {
				return nil, err
			}
			return l.Get(ctx, id)
		}
		l.tvMu.Lock()
		err := l.deleteFromTV(ctx, id, a.TvContentId, false)
		l.tvMu.Unlock()
		if err != nil {
			return nil, err
		}
		a.SyncState = corev1.SyncState_SYNC_STATE_DELETING
		return a, nil
	}
	if a.Deleted {
		return a, nil
	}
	if err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		if err := markDeleted(ctx, tx, id); err != nil {
			return err
		}
		return settle(ctx, tx, []string{id})
	}); err != nil {
		return nil, err
	}
	l.log.Info("deleted artwork", "artwork", id)
	if after, err := l.Get(ctx, id); err == nil {
		return after, nil
	}
	a.Deleted = true
	return a, nil
}

// Crop replaces an artwork in vigo with a crop of its stored image. The new
// artwork takes the original's title, want_on_tv, user tags and vigo
// slideshow position; the original is deleted, and the next TV sync
// replaces the TV copy.
func (l *Library) Crop(ctx context.Context, id string, rect *corev1.Rect) (*corev1.LibraryArtwork, error) {
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	if rect == nil {
		return nil, errs.New(ErrInvalid, "rect is required")
	}
	if _, ok := hashOf(id); !ok {
		return nil, errs.New(ErrUnsupported, "TV-only artworks cannot be edited")
	}
	a, err := l.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Deleted {
		return nil, errs.New(ErrNotFound, "no artwork %s", id)
	}
	data, err := storedImage(ctx, l.pool, id)
	if err != nil {
		return nil, err
	}
	r := image.Rect(int(rect.X), int(rect.Y), int(rect.X+rect.Width), int(rect.Y+rect.Height))
	out, err := imageprep.Crop(data, r)
	if err != nil {
		return nil, errs.Wrap(ErrInvalid, err)
	}
	im, thumb, err := l.prepareImport(out, hashHex(out), a.SourceId, "")
	if err != nil {
		return nil, errs.Wrap(ErrInvalid, err)
	}
	var newID string
	l.importMu.Lock()
	err = pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		var existed bool
		var err error
		newID, existed, err = insertArtwork(ctx, tx, im)
		if err != nil {
			return err
		}
		if existed || newID == id {
			return errs.New(ErrExists, "the crop is identical to an artwork vigo already has")
		}
		// The title moves: clear it first, titles are unique.
		if _, err := tx.Exec(ctx, `UPDATE artworks SET title = NULL, vigo_slideshow_position = 0 WHERE id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE artworks SET title = $2, want_on_tv = $3, vigo_slideshow_position = $4 WHERE id = $1`,
			newID, nullable(a.Title), a.WantOnTv, a.VigoSlideshowPosition); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO artwork_tags (artwork_id, tag, origin)
			SELECT $2, tag, origin FROM artwork_tags WHERE artwork_id = $1 AND origin = 'user'
			ON CONFLICT (artwork_id, tag) DO NOTHING`, id, newID); err != nil {
			return err
		}
		if err := markDeleted(ctx, tx, id); err != nil {
			return err
		}
		return settle(ctx, tx, []string{id, newID})
	})
	l.importMu.Unlock()
	if err != nil {
		return nil, err
	}
	if _, err := l.storeThumbOK(ctx, newID, thumb); err != nil {
		l.log.Error("store thumbnail", "artwork", newID, "err", err)
	}
	l.log.Info("cropped artwork", "artwork", id, "new_artwork", newID)
	l.changed([]string{id, newID}, nil)
	return l.Get(ctx, newID)
}

var builtinSources = map[string]string{
	source.Upload:   "Uploads",
	source.ArtStore: "Art Store",
	source.TV:       "Other TV uploads",
}

// ListSources lists the enabled sources: Uploads, the file sources, the Art
// Store and, when it has artworks, Other TV uploads.
func (l *Library) ListSources(ctx context.Context) ([]*corev1.Source, error) {
	counts := map[string]int32{}
	rows, err := l.pool.Query(ctx, `SELECT a.source_id, count(*) FROM artworks a WHERE NOT `+beingDeleted+` GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	var sid string
	var n int32
	if _, err := pgx.ForEachRow(rows, []any{&sid, &n}, func() error {
		counts[sid] = n
		return nil
	}); err != nil {
		return nil, err
	}
	builtin := func(id string) *corev1.Source {
		return &corev1.Source{Id: id, Kind: id, Display: builtinSources[id], ArtworkCount: counts[id]}
	}
	out := []*corev1.Source{builtin(source.Upload)}
	for _, s := range l.o.Sources.All() {
		p := &corev1.Source{
			Id:           s.ID(),
			Kind:         s.Kind(),
			Display:      s.Display(),
			Syncing:      l.isSyncing(s.ID()),
			ArtworkCount: counts[s.ID()],
		}
		var synced *time.Time
		err := l.pool.QueryRow(ctx, `SELECT last_synced_at, last_error FROM sources WHERE id = $1`, s.ID()).Scan(&synced, &p.LastError)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if synced != nil {
			p.LastSyncedAt = timestamppb.New(*synced)
		}
		out = append(out, p)
	}
	if l.o.Sources.ArtStoreEnabled() {
		out = append(out, builtin(source.ArtStore))
	}
	if counts[source.TV] > 0 {
		out = append(out, builtin(source.TV))
	}
	return out, nil
}

// Sync queues an import pass of a file source.
func (l *Library) Sync(ctx context.Context, sourceID string) error {
	if err := l.requireRunning(); err != nil {
		return err
	}
	if _, ok := l.o.Sources.Get(sourceID); !ok {
		return errs.New(ErrNotFound, "no file source %s", sourceID)
	}
	l.kick(sourceID)
	return nil
}
