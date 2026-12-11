// Package library is vigo's library of artworks: the images it stores in
// the database, imported from browser uploads and file sources, a mirror of
// the TV's content, tags, and TV sync, which brings the TV in line with what
// the user wants on it. See docs/design.md "Art library and sources", whose
// rules this package implements.
package library

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/db"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/metrics"
	"github.com/yuha0/vigo/internal/samsung"
	"github.com/yuha0/vigo/internal/source"
	"github.com/yuha0/vigo/internal/tv"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid argument")
	// ErrUnsupported: the artwork or source cannot do this, e.g. a TV-only
	// artwork has no image to crop.
	ErrUnsupported = errors.New("not supported for this artwork")
	// ErrExists: a title or name is in use.
	ErrExists = errors.New("already exists")
	// ErrConflict: what the caller started from has changed since.
	ErrConflict = errors.New("changed meanwhile")
	// ErrFull: there is no room left, e.g. in the staging area.
	ErrFull = errors.New("no room left")
	// ErrNotRunning: this replica is not the leader.
	ErrNotRunning = errors.New("the library runs on the leader replica only")
)

// TV is what the library needs from internal/tv.
type TV interface {
	ListArt(ctx context.Context, category string) ([]*corev1.Artwork, []string, error)
	Upload(ctx context.Context, r io.Reader, fit imageprep.Fit, matte string) (*corev1.Artwork, error)
	DeleteArt(ctx context.Context, ids []string) ([]string, error)
	Thumbnail(ctx context.Context, contentID string) ([]byte, string, error)
	SetWarning(code, msg string)
	ClearWarning(code string)
	EmitLibraryChanged(artworkIDs, sourceIDs []string)
	SetFavourite(ctx context.Context, contentID string, on bool) error
	VigoSlideshowChanged()
}

var _ TV = (*tv.Service)(nil)

type Options struct {
	DB      *db.DB
	TV      TV
	Sources *source.Registry
	// CacheDir holds generated crop-editor previews. It is emptied by New.
	CacheDir string
	// StagingDir holds browser uploads until they are imported; every
	// replica must reach it. The leader empties it when it starts.
	StagingDir string
	Metrics    *metrics.Metrics
	Log        *slog.Logger
	// SyncInterval spaces import passes of each file source.
	SyncInterval time.Duration
	// TVSyncInterval spaces background TV syncs.
	TVSyncInterval time.Duration
	// MirrorInterval spaces full re-reads of the TV's content list.
	MirrorInterval time.Duration
	// MaxStored bounds the stored image of an import; zero means
	// 7680x4320.
	MaxStoredWidth, MaxStoredHeight int
	// PrepareTV turns a stored image into its TV upload, to know its size
	// (tv_size_bytes); nil means imageprep.Prepare, as internal/tv uploads
	// it. Tests use a smaller canvas.
	PrepareTV func(io.Reader, imageprep.Fit) ([]byte, error)
}

type Library struct {
	o    Options
	pool *pgxpool.Pool
	log  *slog.Logger

	mu      sync.Mutex
	running bool
	syncing map[string]bool
	kicks   map[string]chan struct{}

	// importMu keeps imports one at a time, so generated names and title
	// checks never race.
	importMu sync.Mutex
	// mirrorMu serializes changes to tv_items and artwork links.
	mirrorMu sync.Mutex
	// tvMu keeps uploads and deletions one at a time.
	tvMu sync.Mutex

	tvSyncing  bool
	mirrorKick chan struct{}
	thumbKick  chan struct{}
	deleteKick chan struct{}
	tvSyncKick chan struct{}
	events     chan tvEvent
	media      singleflight.Group
	// decode holds a token while a preview is made: one at a time.
	decode  chan struct{}
	staging *staging
}

type tvEvent struct {
	contentID string
	deleted   bool
}

func New(o Options) (*Library, error) {
	if o.DB == nil || o.TV == nil || o.Sources == nil {
		return nil, errors.New("library: DB, TV and Sources are required")
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Metrics == nil {
		o.Metrics = metrics.New()
	}
	if o.SyncInterval <= 0 {
		o.SyncInterval = 10 * time.Minute
	}
	if o.TVSyncInterval <= 0 {
		o.TVSyncInterval = 10 * time.Minute
	}
	if o.MaxStoredWidth <= 0 || o.MaxStoredHeight <= 0 {
		o.MaxStoredWidth, o.MaxStoredHeight = 7680, 4320
	}
	if o.PrepareTV == nil {
		o.PrepareTV = imageprep.Prepare
	}
	if o.StagingDir == "" {
		o.StagingDir = filepath.Join(os.TempDir(), "vigo-core-staging")
	}
	if o.MirrorInterval <= 0 {
		o.MirrorInterval = 5 * time.Minute
	}
	if o.CacheDir == "" {
		o.CacheDir = filepath.Join(os.TempDir(), "vigo-core-cache")
	}
	if err := emptyDir(o.CacheDir); err != nil {
		return nil, err
	}
	l := &Library{
		o:          o,
		pool:       o.DB.Pool(),
		log:        o.Log,
		syncing:    map[string]bool{},
		kicks:      map[string]chan struct{}{},
		mirrorKick: make(chan struct{}, 1),
		thumbKick:  make(chan struct{}, 1),
		deleteKick: make(chan struct{}, 1),
		tvSyncKick: make(chan struct{}, 1),
		events:     make(chan tvEvent, 256),
		staging:    &staging{dir: o.StagingDir},
		decode:     make(chan struct{}, 1),
	}
	for _, s := range o.Sources.All() {
		l.kicks[s.ID()] = make(chan struct{}, 1)
	}
	return l, nil
}

// emptyDir removes the contents of dir, creating it if needed. The cache is
// disposable; the database is the source of truth.
func emptyDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Run makes the library active on the leader: it records the configured
// sources, mirrors the TV, imports each file source, runs TV syncs and
// cleans the staging area until ctx ends.
func (l *Library) Run(ctx context.Context) error {
	if err := l.prepare(ctx); err != nil {
		return err
	}
	defer func() {
		l.mu.Lock()
		l.running = false
		l.mu.Unlock()
	}()
	var wg sync.WaitGroup
	wg.Go(func() { l.mirrorLoop(ctx) })
	wg.Go(func() { l.thumbLoop(ctx) })
	wg.Go(func() { l.tvSyncLoop(ctx) })
	wg.Go(func() { l.stagingLoop(ctx) })
	for _, s := range l.o.Sources.All() {
		wg.Go(func() { l.sourceLoop(ctx, s) })
	}
	wg.Wait()
	return nil
}

func (l *Library) prepare(ctx context.Context) error {
	for _, s := range l.o.Sources.All() {
		_, err := l.pool.Exec(ctx, `
			INSERT INTO sources (id, kind, display) VALUES ($1, $2, $3)
			ON CONFLICT (id) DO UPDATE SET kind = $2, display = $3`, s.ID(), s.Kind(), s.Display())
		if err != nil {
			return err
		}
	}
	// Transfers interrupted by a restart are retried; recorded deletions
	// stay recorded.
	if _, err := l.pool.Exec(ctx, `
		UPDATE artworks SET sync_state = CASE sync_state WHEN 'UPLOADING' THEN 'PENDING_UPLOAD' ELSE 'PENDING_DELETE' END
		WHERE sync_state IN ('UPLOADING', 'DELETING')`); err != nil {
		return err
	}
	// Mirror the TV once before serving, so a fresh database does not
	// briefly show no TV artworks. An unavailable TV fails fast and is left
	// to the mirror loop.
	l.refreshMirror(ctx)
	l.mu.Lock()
	l.running = true
	l.mu.Unlock()
	l.updateCounts(ctx)
	return nil
}

func (l *Library) isRunning() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// TVContentAdded implements tv.LibraryHook.
func (l *Library) TVContentAdded(contentID string) {
	select {
	case l.events <- tvEvent{contentID: contentID}:
	default:
		signal(l.mirrorKick)
	}
}

// TVContentDeleted implements tv.LibraryHook. The event is proof of
// deletion; if it cannot be queued, two complete listings will prove it.
func (l *Library) TVContentDeleted(contentID string) {
	select {
	case l.events <- tvEvent{contentID: contentID, deleted: true}:
	default:
		l.log.Warn("library event queue full; relying on listings", "content_id", contentID)
		signal(l.mirrorKick)
	}
}

// TVRefreshed implements tv.LibraryHook.
func (l *Library) TVRefreshed() { signal(l.mirrorKick) }

func (l *Library) mirrorLoop(ctx context.Context) {
	t := time.NewTicker(l.o.MirrorInterval)
	defer t.Stop()
	l.refreshMirror(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.refreshMirror(ctx)
		case <-l.mirrorKick:
			l.refreshMirror(ctx)
		case <-l.deleteKick:
			l.tvMu.Lock()
			l.deletions(ctx)
			l.tvMu.Unlock()
		case ev := <-l.events:
			if ev.deleted {
				l.contentDeleted(ctx, ev.contentID, "event")
			} else {
				l.refreshMirror(ctx)
			}
		}
	}
}

func (l *Library) sourceLoop(ctx context.Context, s source.Source) {
	t := time.NewTicker(l.o.SyncInterval)
	defer t.Stop()
	kick := l.kicks[s.ID()]
	l.pass(ctx, s)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
		l.pass(ctx, s)
	}
}

// kick queues a pass of the source.
func (l *Library) kick(sourceID string) {
	if ch, ok := l.kicks[sourceID]; ok {
		signal(ch)
	}
}

func (l *Library) setSyncing(id string, on bool) {
	l.mu.Lock()
	l.syncing[id] = on
	l.mu.Unlock()
	l.changed(nil, []string{id})
}

func (l *Library) isSyncing(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.syncing[id]
}

// changed announces changes on WatchEvents and refreshes the gauges.
func (l *Library) changed(artworkIDs, sourceIDs []string) {
	if len(artworkIDs) == 0 && len(sourceIDs) == 0 {
		return
	}
	l.o.TV.EmitLibraryChanged(artworkIDs, sourceIDs)
	// Artworks coming and going can change vigo's slideshow.
	l.o.TV.VigoSlideshowChanged()
	l.updateCounts(context.Background())
}

var allStates = []string{"in_sync", "pending_upload", "uploading", "pending_delete", "deleting", "error", "tv_only", "library_only"}

func (l *Library) updateCounts(ctx context.Context) {
	rows, err := l.pool.Query(ctx, `SELECT sync_state, count(*) FROM artworks GROUP BY sync_state`)
	if err != nil {
		return
	}
	counts := map[string]float64{}
	for rows.Next() {
		var st string
		var n int64
		if rows.Scan(&st, &n) == nil {
			counts[strings.ToLower(st)] = float64(n)
		}
	}
	rows.Close()
	for _, st := range allStates {
		l.o.Metrics.LibraryArtworks.WithLabelValues(st).Set(counts[st])
	}
	var stored int64
	if l.pool.QueryRow(ctx, `SELECT COALESCE(sum(length(data)), 0) FROM artwork_images`).Scan(&stored) == nil {
		l.o.Metrics.LibraryBytes.Set(float64(stored))
	}
}

// enabledSources are the sources whose artworks are listed.
func (l *Library) enabledSources() []string { return l.o.Sources.EnabledIDs() }

// tvUnavailable reports errors meaning the TV cannot be asked right now.
// Work is left pending for a later pass rather than marked failed.
func tvUnavailable(err error) bool {
	for _, e := range []error{
		tv.ErrUnreachable, tv.ErrNotConnected, tv.ErrNoArtHost, tv.ErrNotPaired,
		tv.ErrStandbyReplica, tv.ErrPoweredOff, tv.ErrNoHost, samsung.ErrUnauthorized,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}
