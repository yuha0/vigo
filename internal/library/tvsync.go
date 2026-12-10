package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/tv"
)

// TV sync (docs/design.md "TV sync") brings the TV in line with want_on_tv:
// mirror, delete, check the limit, upload. The Sync button and the
// background loop run the same operation, one at a time.

const (
	// DefaultTVStorageLimit is the limit for vigo's uploads on the TV until
	// the user sets one.
	DefaultTVStorageLimit int64 = 5_000_000_000
	minTVStorageLimit     int64 = 100_000_000

	warnTVStorage = "tv_storage"
	tvSyncSection = "tv_sync"
)

type tvSyncSettings struct {
	LimitBytes int64 `json:"limit_bytes,omitempty"`
}

func (l *Library) storageLimit(ctx context.Context) (int64, error) {
	var s tvSyncSettings
	if _, err := l.o.DB.ReadConfig(ctx, tvSyncSection, &s); err != nil {
		return 0, err
	}
	if s.LimitBytes <= 0 {
		return DefaultTVStorageLimit, nil
	}
	return s.LimitBytes, nil
}

// storage computes the TV storage figures. Only vigo's own uploads count:
// the TV reports no size for anything else (docs/tv-api.md §5 "Storage
// limits").
func (l *Library) storage(ctx context.Context) (*corev1.TVStorage, error) {
	limit, err := l.storageLimit(ctx)
	if err != nil {
		return nil, err
	}
	st := &corev1.TVStorage{LimitBytes: limit}
	// Uploads on the TV now; the planned figure leaves out those the next
	// sync deletes and adds the wanted artworks it uploads.
	err = l.pool.QueryRow(ctx, `
		WITH present AS (
			SELECT u.content_id, u.bytes FROM uploads u
			JOIN tv_items t ON t.content_id = u.content_id AND t.gone_at IS NULL),
		leaving AS (
			SELECT a.tv_content_id AS content_id FROM artworks a
			WHERE a.hash IS NOT NULL AND a.tv_content_id IS NOT NULL AND (a.deleted_at IS NOT NULL OR NOT a.want_on_tv)
			UNION SELECT content_id FROM tv_deletions)
		SELECT
			(SELECT COALESCE(sum(bytes), 0) FROM present),
			(SELECT COALESCE(sum(bytes), 0) FROM present WHERE content_id NOT IN (SELECT content_id FROM leaving))
			+ (SELECT COALESCE(sum(tv_size_bytes), 0) FROM artworks
			   WHERE hash IS NOT NULL AND want_on_tv AND deleted_at IS NULL AND tv_content_id IS NULL)`).
		Scan(&st.UsedBytes, &st.PlannedBytes)
	if err != nil {
		return nil, err
	}
	st.OverLimit = st.PlannedBytes > st.LimitBytes
	for kind, v := range map[string]int64{"used": st.UsedBytes, "planned": st.PlannedBytes, "limit": st.LimitBytes} {
		l.o.Metrics.TVStorageBytes.WithLabelValues(kind).Set(float64(v))
	}
	return st, nil
}

// TVStorage returns the storage figures and the artworks that count
// against the limit, largest first.
func (l *Library) TVStorage(ctx context.Context) (*corev1.TVStorage, []*corev1.LibraryArtwork, error) {
	st, err := l.storage(ctx)
	if err != nil {
		return nil, nil, err
	}
	arts, err := l.query(ctx, ` WHERE a.hash IS NOT NULL AND a.deleted_at IS NULL AND (a.want_on_tv OR a.tv_content_id IS NOT NULL)
		ORDER BY COALESCE(u.bytes, a.tv_size_bytes) DESC, a.id`)
	if err != nil {
		return nil, nil, err
	}
	return st, arts, nil
}

// SetTVStorageLimit stores the limit and returns the figures against it.
func (l *Library) SetTVStorageLimit(ctx context.Context, limit int64) (*corev1.TVStorage, error) {
	if limit < minTVStorageLimit {
		return nil, errs.New(ErrInvalid, "the limit must be at least %d bytes", minTVStorageLimit)
	}
	if err := l.o.DB.WriteConfig(ctx, tvSyncSection, tvSyncSettings{LimitBytes: limit}); err != nil {
		return nil, err
	}
	st, err := l.storage(ctx)
	if err != nil {
		return nil, err
	}
	if !st.OverLimit {
		l.o.TV.ClearWarning(warnTVStorage)
	}
	return st, nil
}

// SetWantOnTV marks artworks in vigo as wanted on the TV or not. errs[i]
// is the outcome for ids[i].
func (l *Library) SetWantOnTV(ctx context.Context, ids []string, want bool) ([]error, error) {
	if err := checkBatch(ids); err != nil {
		return nil, err
	}
	out := make([]error, len(ids))
	var affected []string
	for i, id := range ids {
		err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			var hash *string
			var deleted bool
			err := tx.QueryRow(ctx, `SELECT hash, deleted_at IS NOT NULL FROM artworks WHERE id = $1 FOR UPDATE`, id).Scan(&hash, &deleted)
			switch {
			case errors.Is(err, pgx.ErrNoRows) || (err == nil && deleted):
				return errs.New(ErrNotFound, "no artwork %s", id)
			case err != nil:
				return err
			case hash == nil:
				return errs.New(ErrUnsupported, "%s is on the TV only; vigo has no image of it to send", id)
			}
			if _, err := tx.Exec(ctx, `UPDATE artworks SET want_on_tv = $2 WHERE id = $1`, id, want); err != nil {
				return err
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

// SyncTV queues a TV sync and returns the storage figures it will plan
// with.
func (l *Library) SyncTV(ctx context.Context) (*corev1.TVStorage, error) {
	if err := l.requireRunning(); err != nil {
		return nil, err
	}
	st, err := l.storage(ctx)
	if err != nil {
		return nil, err
	}
	signal(l.tvSyncKick)
	return st, nil
}

func (l *Library) tvSyncLoop(ctx context.Context) {
	t := time.NewTicker(l.o.TVSyncInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.tvSyncKick:
		}
		if err := l.tvSync(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, errTVUnavailable) {
			l.log.Error("TV sync failed", "err", err)
		}
	}
}

// tvSync runs one TV sync. An unavailable TV stops it; the rest waits for
// the next.
func (l *Library) tvSync(ctx context.Context) error {
	l.tvMu.Lock()
	defer l.tvMu.Unlock()
	if err := l.refreshMirror(ctx); err != nil {
		if tvUnavailable(err) {
			return fmt.Errorf("%w: %w", errTVUnavailable, err)
		}
		return err
	}
	if err := l.deletions(ctx); err != nil {
		return err
	}
	st, err := l.storage(ctx)
	if err != nil {
		return err
	}
	if st.OverLimit {
		l.o.TV.SetWarning(warnTVStorage, fmt.Sprintf(
			"The artworks wanted on the TV need %s, more than the TV storage limit of %s; nothing was uploaded. Remove some from the TV in the Gallery's TV storage screen, or raise the limit.",
			formatBytes(st.PlannedBytes), formatBytes(st.LimitBytes)))
		l.log.Warn("TV sync over the storage limit; uploading nothing", "planned", st.PlannedBytes, "limit", st.LimitBytes)
		return nil
	}
	l.o.TV.ClearWarning(warnTVStorage)
	return l.uploads(ctx)
}

func formatBytes(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	default:
		return fmt.Sprintf("%d KB", n/1000)
	}
}

// uploads sends the wanted artworks that are not on the TV, oldest first,
// one at a time. Callers hold tvMu.
func (l *Library) uploads(ctx context.Context) error {
	rows, err := l.pool.Query(ctx, `
		SELECT id FROM artworks
		WHERE hash IS NOT NULL AND want_on_tv AND deleted_at IS NULL AND tv_content_id IS NULL
		ORDER BY added_at, id`)
	if err != nil {
		return err
	}
	todo, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range todo {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		setState(ctx, l.pool, id, stateUploading, "")
		l.changed([]string{id}, nil)
		data, err := storedImage(ctx, l.pool, id)
		if err != nil {
			setState(ctx, l.pool, id, stateError, "read the stored image: "+err.Error())
			l.changed([]string{id}, nil)
			continue
		}
		art, err := l.o.TV.Upload(ctx, bytes.NewReader(data), imageprep.FitPad, "")
		switch {
		case tvUnavailable(err):
			setState(ctx, l.pool, id, statePendingUpload, "")
			l.changed([]string{id}, nil)
			return fmt.Errorf("%w: %w", errTVUnavailable, err)
		case err != nil:
			setState(ctx, l.pool, id, stateError, "upload: "+err.Error())
			l.changed([]string{id}, nil)
			continue
		}
		if err := l.link(ctx, id, art); err != nil {
			return err
		}
		l.log.Info("uploaded artwork", "artwork", id, "content_id", art.ContentId)
		l.changed([]string{id}, nil)
	}
	return nil
}

// deletions deletes from the TV the copies of artworks in vigo that are no
// longer wanted there or were deleted in vigo, and the TV-only uploads
// recorded for deletion. Only uploads are ever deleted, and each deletion is
// recorded before it is sent. The whole batch goes in one request; if the
// TV refuses it, each item is tried on its own so one bad item cannot block
// the rest. Callers hold tvMu.
func (l *Library) deletions(ctx context.Context) error {
	rows, err := l.pool.Query(ctx, `
		SELECT a.id, a.tv_content_id, COALESCE(t.content_type, '')
		FROM artworks a LEFT JOIN tv_items t ON t.content_id = a.tv_content_id
		WHERE a.tv_content_id IS NOT NULL AND (
		      (a.hash IS NOT NULL AND (a.deleted_at IS NOT NULL OR NOT a.want_on_tv))
		   OR (a.hash IS NULL AND EXISTS (SELECT 1 FROM tv_deletions d WHERE d.content_id = a.tv_content_id)))
		ORDER BY a.updated_at, a.id`)
	if err != nil {
		return err
	}
	type victim struct{ id, cid, ctype string }
	var todo []victim
	var v victim
	if _, err := pgx.ForEachRow(rows, []any{&v.id, &v.cid, &v.ctype}, func() error {
		todo = append(todo, v)
		return nil
	}); err != nil {
		return err
	}
	var batch []victim
	for _, v := range todo {
		if v.ctype != "" && v.ctype != "mobile" {
			setState(ctx, l.pool, v.id, stateError, "refusing to delete "+v.cid+": it is not an upload")
			continue
		}
		if _, err := l.pool.Exec(ctx, `INSERT INTO tv_deletions (content_id, artwork_id) VALUES ($1, $2) ON CONFLICT (content_id) DO NOTHING`, v.cid, v.id); err != nil {
			return err
		}
		setState(ctx, l.pool, v.id, stateDeleting, "")
		batch = append(batch, v)
	}
	if len(batch) == 0 {
		return nil
	}
	ids, cids := make([]string, len(batch)), make([]string, len(batch))
	for i, v := range batch {
		ids[i], cids[i] = v.id, v.cid
	}
	l.changed(ids, nil)

	deleted, err := l.o.TV.DeleteArt(ctx, cids)
	if tvUnavailable(err) {
		for _, v := range batch {
			setState(ctx, l.pool, v.id, statePendingDelete, "")
		}
		l.changed(ids, nil)
		return fmt.Errorf("%w: %w", errTVUnavailable, err)
	}
	done := map[string]bool{}
	if err == nil {
		for _, cid := range deleted {
			done[cid] = true
			l.contentDeleted(ctx, cid, "vigo")
		}
		l.log.Info("deleted artworks from the TV", "count", len(deleted))
	} else {
		l.log.Warn("batch deletion refused; deleting one at a time", "count", len(batch), "err", err)
	}
	for _, v := range batch {
		if done[v.cid] {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := l.deleteFromTV(ctx, v.id, v.cid, true); err != nil {
			return err
		}
	}
	return nil
}

// deleteFromTV records the deletion, sends it and applies the result. For
// a sync, failures are recorded on the artwork and retried by later syncs.
// For an immediate request, a failure withdraws the recorded deletion and
// is returned, so nothing has changed.
func (l *Library) deleteFromTV(ctx context.Context, id, cid string, fromSync bool) error {
	if _, err := l.pool.Exec(ctx, `INSERT INTO tv_deletions (content_id, artwork_id) VALUES ($1, $2) ON CONFLICT (content_id) DO NOTHING`, cid, id); err != nil {
		return err
	}
	if fromSync {
		setState(ctx, l.pool, id, stateDeleting, "")
		l.changed([]string{id}, nil)
	}
	_, err := l.o.TV.DeleteArt(ctx, []string{cid})
	switch {
	case err == nil, errors.Is(err, tv.ErrNotFound):
		l.contentDeleted(ctx, cid, "vigo")
		l.log.Info("deleted artwork from the TV", "artwork", id, "content_id", cid)
		return nil
	case !fromSync:
		l.pool.Exec(context.WithoutCancel(ctx), `DELETE FROM tv_deletions WHERE content_id = $1`, cid)
		return err
	case tvUnavailable(err):
		setState(ctx, l.pool, id, statePendingDelete, "")
		l.changed([]string{id}, nil)
		return fmt.Errorf("%w: %w", errTVUnavailable, err)
	default:
		setState(ctx, l.pool, id, stateError, "delete from the TV: "+err.Error())
		l.changed([]string{id}, nil)
		return nil
	}
}
