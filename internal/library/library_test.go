package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/db/dbtest"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/metrics"
	"github.com/yuha0/vigo/internal/samsung/fake"
	"github.com/yuha0/vigo/internal/source"
	_ "github.com/yuha0/vigo/internal/source/file"
	"github.com/yuha0/vigo/internal/tv"
)

type env struct {
	t       *testing.T
	ctx     context.Context
	lib     *Library
	tv      *fake.TV
	svc     *tv.Service
	root    string
	src     source.Source
	m       *metrics.Metrics
	staging string
}

// smallPrepare runs the upload pipeline on a 64x36 canvas: the sync logic
// does not depend on the size, and 3840x2160 under -race costs seconds per
// upload. TestRealSizePipeline keeps the real size end to end.
func smallPrepare(r io.Reader, fit imageprep.Fit) ([]byte, error) {
	return imageprep.PrepareTo(r, fit, 64, 36)
}

type envOptions struct {
	// sources are extra --source values after the file source "art".
	sources []string
	prepare func(io.Reader, imageprep.Fit) ([]byte, error)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, envOptions{})
}

func newEnvWith(t *testing.T, o envOptions) *env {
	t.Helper()
	if o.prepare == nil {
		o.prepare = smallPrepare
	}
	e := dbtest.Open(t)
	ctx := context.Background()
	// The database store, as in production: uploads it records count
	// against the TV storage limit.
	st := e.DB.TV()
	if err := st.SetToken(ctx, fake.Token, "vigo"); err != nil {
		t.Fatal(err)
	}
	ftv := fake.New()
	m := metrics.New()
	svc, err := tv.New(tv.Options{
		Defaults:       tv.Config{Host: "tv.test", Port: 8002, ClientName: "vigo"},
		Store:          st,
		NewClient:      ftv.Client,
		Metrics:        m,
		PollInterval:   time.Hour,
		RequestTimeout: 2 * time.Second,
		ReconnectMin:   5 * time.Millisecond,
		ReconnectMax:   20 * time.Millisecond,
		Prepare:        o.prepare,
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { svc.Run(runCtx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	root := t.TempDir()
	reg, err := source.NewRegistry(append([]string{"file://" + root + "?id=art"}, o.sources...))
	if err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	lib, err := New(Options{
		DB: e.DB, TV: svc, Sources: reg, CacheDir: t.TempDir(), StagingDir: staging, Metrics: m,
		PrepareTV: o.prepare, MaxStoredWidth: 400, MaxStoredHeight: 400,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLibraryHook(lib)
	src, _ := reg.Get("art")
	env := &env{t: t, ctx: ctx, lib: lib, tv: ftv, svc: svc, root: root, src: src, m: m, staging: staging}
	// Connected first, as the leader's start is in practice: prepare mirrors
	// the TV once and leaves a failed listing to the mirror loop.
	env.waitConnected()
	if err := lib.prepare(ctx); err != nil {
		t.Fatal(err)
	}
	return env
}

func (e *env) setReachable(ok bool) {
	e.t.Helper()
	e.tv.SetReachable(ok)
	if ok {
		e.waitConnected()
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.svc.Status().Connection == corev1.ConnectionState_CONNECTION_STATE_CONNECTED {
		if time.Now().After(deadline) {
			e.t.Fatal("TV never disconnected")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) waitConnected() {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if e.svc.Status().Connection == corev1.ConnectionState_CONNECTION_STATE_CONNECTED {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("TV never connected")
}

// drain applies queued TV events, as the mirror loop would.
func (e *env) drain() {
	for {
		select {
		case ev := <-e.lib.events:
			if ev.deleted {
				e.lib.contentDeleted(e.ctx, ev.contentID, "event")
			} else {
				e.lib.refreshMirror(e.ctx)
			}
		case <-e.lib.mirrorKick:
		default:
			return
		}
	}
}

// pass runs an import pass of the file source.
func (e *env) pass() {
	e.t.Helper()
	e.drain()
	e.lib.pass(e.ctx, e.src)
	e.drain()
}

// sync runs a TV sync.
func (e *env) sync() error {
	e.t.Helper()
	e.drain()
	err := e.lib.tvSync(e.ctx)
	e.drain()
	return err
}

func jpegOf(w, h, seed int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(seed * 40), uint8(x), uint8(y), 255})
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

// writeImage writes a distinct small JPEG; seed varies the content.
func (e *env) writeImage(rel string, w, h, seed int) {
	e.t.Helper()
	p := filepath.Join(e.root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, jpegOf(w, h, seed), 0o644); err != nil {
		e.t.Fatal(err)
	}
	// Distinct mtimes even within one clock tick.
	when := time.Now().Add(time.Duration(seed) * time.Second)
	os.Chtimes(p, when, when)
}

func (e *env) artworks() map[string]*corev1.LibraryArtwork {
	e.t.Helper()
	resp, err := e.lib.List(e.ctx, &corev1.ListArtworksRequest{IncludeDeleting: true, PageSize: 500})
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]*corev1.LibraryArtwork{}
	for _, a := range resp.Artworks {
		out[a.Id] = a
	}
	return out
}

func (e *env) get(id string) *corev1.LibraryArtwork {
	e.t.Helper()
	a, err := e.lib.Get(e.ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

// byPath finds the file-source artwork imported from rel.
func (e *env) byPath(rel string) *corev1.LibraryArtwork {
	for _, a := range e.artworks() {
		for _, r := range a.Sources {
			if r.Path == rel {
				return a
			}
		}
	}
	return nil
}

func (e *env) fileExists(rel string) bool {
	_, err := os.Stat(filepath.Join(e.root, rel))
	return err == nil
}

func (e *env) want(on bool, ids ...string) {
	e.t.Helper()
	res, err := e.lib.SetWantOnTV(e.ctx, ids, on)
	if err != nil {
		e.t.Fatal(err)
	}
	for i, r := range res {
		if r != nil {
			e.t.Fatalf("SetWantOnTV(%s): %v", ids[i], r)
		}
	}
}

func (e *env) sends() int {
	n := 0
	for _, c := range e.tv.Calls() {
		if strings.HasPrefix(c, "send_image") {
			n++
		}
	}
	return n
}

func hasTag(a *corev1.LibraryArtwork, tag string) bool {
	return slices.ContainsFunc(a.Tags, func(t *corev1.Tag) bool { return t.Name == tag })
}

func hasWarning(svc *tv.Service, code string) bool {
	return slices.ContainsFunc(svc.Status().Warnings, func(w *corev1.Warning) bool { return w.Code == code })
}

func state(a *corev1.LibraryArtwork) corev1.SyncState {
	if a == nil {
		return corev1.SyncState_SYNC_STATE_UNSPECIFIED
	}
	return a.SyncState
}

// seeded imports six files, a.jpg through f.jpg, and puts them on the TV.
func seeded(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	var ids []string
	for i, n := range []string{"a", "b", "c", "d", "e", "f"} {
		e.writeImage(n+".jpg", 64, 36, i+1)
	}
	e.pass()
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		ids = append(ids, e.byPath(n+".jpg").Id)
	}
	e.want(true, ids...)
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		a := e.byPath(n + ".jpg")
		if state(a) != corev1.SyncState_SYNC_STATE_IN_SYNC || !a.OnTv || !e.tv.Has(a.TvContentId) {
			t.Fatalf("%s.jpg not on the TV after a sync: %v", n, a)
		}
	}
	return e
}

func TestImportFileSource(t *testing.T) {
	e := newEnv(t)
	e.writeImage("2024/winter.jpg", 64, 36, 1)
	e.writeImage("portrait.jpg", 36, 64, 2)
	e.writeImage(".hidden.jpg", 64, 36, 3)
	big := jpegOf(800, 450, 4)
	os.WriteFile(filepath.Join(e.root, "big.jpg"), big, 0o644)
	// The same content twice is one artwork.
	os.MkdirAll(filepath.Join(e.root, "copy"), 0o755)
	os.WriteFile(filepath.Join(e.root, "copy/winter.jpg"), jpegOf(64, 36, 1), 0o644)
	e.pass()

	a := e.byPath("2024/winter.jpg")
	if a == nil {
		t.Fatal("not imported")
	}
	hash := strings.TrimPrefix(a.Id, "sha256:")
	if a.SourceId != "art" || a.Name != "UPLOAD-"+hash[:8] || a.DisplayName != a.Name || a.Title != "" {
		t.Errorf("artwork = %v", a)
	}
	if state(a) != corev1.SyncState_SYNC_STATE_LIBRARY_ONLY || a.WantOnTv || a.OnTv || a.TvSizeBytes == 0 {
		t.Errorf("a new import is in vigo only: %v", a)
	}
	if len(a.Sources) != 2 || !hasTag(a, "folder/2024") || !hasTag(a, "folder/copy") || !hasTag(a, "issue/low-resolution") {
		t.Errorf("paths and tags: %v %v", a.Sources, a.Tags)
	}
	if hasTag(a, "issue/aspect-ratio") {
		t.Error("16:9 image tagged aspect-ratio")
	}
	if p := e.byPath("portrait.jpg"); p == nil || !hasTag(p, "issue/aspect-ratio") || p.Width != 36 {
		t.Errorf("portrait = %v", p)
	}
	if e.byPath(".hidden.jpg") != nil {
		t.Error("hidden file imported")
	}
	// Stored scaled down to the box, never up.
	if b := e.byPath("big.jpg"); b == nil || b.Width != 400 || b.Height != 225 {
		t.Errorf("big = %v", b)
	}
	if e.sends() != 0 {
		t.Error("importing uploaded to the TV")
	}
	data, err := storedImage(e.ctx, e.lib.pool, a.Id)
	if err != nil || !bytes.HasPrefix(data, []byte{0xFF, 0xD8}) {
		t.Errorf("stored image: %v", err)
	}
	if _, _, st, _ := e.lib.StoredThumbnail(e.ctx, a.Id); st != thumbOK {
		t.Errorf("thumbnail status %q", st)
	}
	if testutil.ToFloat64(e.m.LibraryBytes) == 0 {
		t.Error("vigo_library_bytes not set")
	}
}

func TestSourceNeverDeletesOrChanges(t *testing.T) {
	e := newEnv(t)
	e.writeImage("a.jpg", 64, 36, 1)
	e.writeImage("b.jpg", 64, 36, 2)
	e.pass()
	a, b := e.byPath("a.jpg"), e.byPath("b.jpg")

	os.Remove(filepath.Join(e.root, "b.jpg"))
	e.writeImage("a.jpg", 64, 36, 9)
	e.pass()
	if got := e.get(b.Id); got == nil || got.Deleted {
		t.Errorf("removing the file deleted its artwork: %v", got)
	}
	if got := e.get(a.Id); got == nil || got.Deleted {
		t.Errorf("changing the file deleted its old artwork: %v", got)
	}
	if n := e.byPath("a.jpg"); n == nil || n.Id == a.Id {
		t.Errorf("new content not imported: %v", n)
	}
}

func TestDeletedImportIsNotRevived(t *testing.T) {
	e := newEnv(t)
	e.writeImage("a.jpg", 64, 36, 1)
	e.pass()
	a := e.byPath("a.jpg")
	if _, err := e.lib.Delete(e.ctx, a.Id); err != nil {
		t.Fatal(err)
	}
	if e.get(a.Id) != nil {
		t.Error("an artwork not on the TV stays after deletion")
	}
	if !e.fileExists("a.jpg") {
		t.Fatal("deleting in vigo touched the source")
	}
	// Unchanged content, even with a new modification time, stays deleted.
	when := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(e.root, "a.jpg"), when, when)
	e.pass()
	if e.get(a.Id) != nil {
		t.Error("deleted artwork imported again")
	}
	// A copy at another path in the same source too.
	data, _ := os.ReadFile(filepath.Join(e.root, "a.jpg"))
	os.WriteFile(filepath.Join(e.root, "again.jpg"), data, 0o644)
	e.pass()
	if e.get(a.Id) != nil {
		t.Error("deleted artwork imported again from a copy")
	}
	e.writeImage("a.jpg", 64, 36, 5)
	e.pass()
	if e.byPath("a.jpg") == nil {
		t.Error("new content not imported")
	}
}

func TestTVSync(t *testing.T) {
	e := seeded(t)
	a, b := e.byPath("a.jpg"), e.byPath("b.jpg")
	if a.TvSizeBytes == 0 || !hasTag(a, "status/on-tv") || !hasTag(a, "tv-category/MY-C0002") {
		t.Errorf("synced artwork = %v", a)
	}
	if _, ok := e.artworks()["tv:"+a.TvContentId]; ok {
		t.Error("vigo's upload also listed as an other TV upload")
	}
	before := e.sends()
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	if e.sends() != before {
		t.Error("a sync with nothing to do uploaded")
	}

	// Not wanted any more: deleted from the TV, kept in vigo.
	e.want(false, a.Id)
	if got := e.get(a.Id); state(got) != corev1.SyncState_SYNC_STATE_PENDING_DELETE || got.Deleted {
		t.Errorf("unwanted on the TV: %v", got)
	}
	// Deleted in vigo while on the TV: listed as deleted until the sync.
	if _, err := e.lib.Delete(e.ctx, b.Id); err != nil {
		t.Fatal(err)
	}
	if got := e.get(b.Id); got == nil || !got.Deleted || state(got) != corev1.SyncState_SYNC_STATE_PENDING_DELETE {
		t.Errorf("deleted in vigo: %v", got)
	}
	if _, ok := e.artworks()[b.Id]; !ok {
		t.Error("deleted artwork still on the TV not listed with include_deleting")
	}
	resp, _ := e.lib.List(e.ctx, &corev1.ListArtworksRequest{})
	if slices.ContainsFunc(resp.Artworks, func(x *corev1.LibraryArtwork) bool { return x.Id == b.Id }) {
		t.Error("deleted artwork listed without include_deleting")
	}
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	if e.tv.Has(a.TvContentId) || e.tv.Has(b.TvContentId) {
		t.Error("TV copies not deleted")
	}
	if got := e.get(a.Id); state(got) != corev1.SyncState_SYNC_STATE_LIBRARY_ONLY || got.OnTv {
		t.Errorf("after the sync: %v", got)
	}
	if e.get(b.Id) != nil {
		t.Error("deleted artwork still there after its TV copy went")
	}
	var pending int
	e.lib.pool.QueryRow(e.ctx, `SELECT count(*) FROM tv_deletions`).Scan(&pending)
	if pending != 0 {
		t.Errorf("%d deletion records left", pending)
	}
	if !e.fileExists("a.jpg") || !e.fileExists("b.jpg") {
		t.Error("a TV sync touched the source")
	}

	// Art Store and other TV uploads cannot be sent.
	res, _ := e.lib.SetWantOnTV(e.ctx, []string{"tv:SAM-S2701"}, true)
	if !errors.Is(res[0], ErrUnsupported) {
		t.Errorf("want an Art Store item: %v", res[0])
	}
}

func TestStorageLimit(t *testing.T) {
	e := newEnv(t)
	for i, n := range []string{"a", "b", "c"} {
		e.writeImage(n+".jpg", 64, 36, i+1)
	}
	e.pass()
	a, b, c := e.byPath("a.jpg"), e.byPath("b.jpg"), e.byPath("c.jpg")
	e.want(true, a.Id)
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	a = e.get(a.Id)

	st, arts, err := e.lib.TVStorage(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.LimitBytes != DefaultTVStorageLimit || st.UsedBytes != a.TvSizeBytes || st.PlannedBytes != a.TvSizeBytes || st.OverLimit || len(arts) != 1 {
		t.Errorf("storage = %v, %d artworks", st, len(arts))
	}
	if _, err := e.lib.SetTVStorageLimit(e.ctx, 1000); !errors.Is(err, ErrInvalid) {
		t.Errorf("tiny limit: %v", err)
	}

	// A limit that fits a and one more: wanting b and c is over it.
	limit := a.TvSizeBytes + b.TvSizeBytes + c.TvSizeBytes/2
	e.lib.o.DB.WriteConfig(e.ctx, tvSyncSection, tvSyncSettings{LimitBytes: limit})
	e.want(true, b.Id, c.Id)
	st, err = e.lib.SyncTV(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.OverLimit || st.PlannedBytes != a.TvSizeBytes+b.TvSizeBytes+c.TvSizeBytes {
		t.Errorf("planned = %v", st)
	}
	before := e.sends()
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	if e.sends() != before || !hasWarning(e.svc, warnTVStorage) {
		t.Errorf("over the limit: %d uploads, warning %v", e.sends()-before, hasWarning(e.svc, warnTVStorage))
	}
	// Deletions still happen, and make room.
	e.want(false, a.Id)
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	if e.tv.Has(a.TvContentId) {
		t.Error("deletion skipped over the limit")
	}
	if got := e.get(b.Id); !got.OnTv || !e.get(c.Id).OnTv || hasWarning(e.svc, warnTVStorage) {
		t.Errorf("after making room: b %v, warning %v", got, hasWarning(e.svc, warnTVStorage))
	}
	if v := testutil.ToFloat64(e.m.TVStorageBytes.WithLabelValues("limit")); v != float64(limit) {
		t.Errorf("limit gauge = %v", v)
	}
}

func TestDeletedOnTVStaysInVigo(t *testing.T) {
	t.Run("by event", func(t *testing.T) {
		e := seeded(t)
		a := e.byPath("c.jpg")
		// Someone deletes the upload on the TV; the art channel reports it.
		if _, err := e.svc.DeleteArt(e.ctx, []string{a.TvContentId}); err != nil {
			t.Fatal(err)
		}
		e.drain()
		got := e.get(a.Id)
		if got == nil || got.WantOnTv || got.OnTv || state(got) != corev1.SyncState_SYNC_STATE_LIBRARY_ONLY {
			t.Fatalf("after the event: %v", got)
		}
		before := e.sends()
		e.sync()
		e.pass()
		if e.sends() != before {
			t.Error("artwork deleted on the TV was put back")
		}
		if !e.fileExists("c.jpg") || e.get(a.Id) == nil {
			t.Error("deletion on the TV deleted from vigo or the source")
		}
	})
	t.Run("by two listings", func(t *testing.T) {
		e := seeded(t)
		a := e.byPath("d.jpg")
		e.tv.RemoveSilently(a.TvContentId)
		if err := e.lib.refreshMirror(e.ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.get(a.Id); !got.OnTv {
			t.Fatalf("one listing already counted as proof: %v", got)
		}
		// Failed listings never count, whatever the reason.
		e.tv.FailNext("get_content_list", errors.New("truncated reply"))
		if err := e.lib.refreshMirror(e.ctx); err == nil {
			t.Fatal("failed listing reported success")
		}
		e.setReachable(false)
		e.lib.refreshMirror(e.ctx)
		e.lib.refreshMirror(e.ctx)
		e.setReachable(true)
		if got := e.get(a.Id); !got.OnTv {
			t.Fatalf("failed listings counted: %v", got)
		}
		if err := e.lib.refreshMirror(e.ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.get(a.Id); got == nil || got.OnTv || got.WantOnTv {
			t.Fatalf("after the second complete listing: %v", got)
		}
	})
}

func TestVigoDeletionIsNotMirroredBack(t *testing.T) {
	e := seeded(t)
	a := e.byPath("e.jpg")
	// vigo deletes the TV copy of a wanted artwork, as a sync interrupted by
	// a want change could; the recorded deletion keeps image_deleted from
	// reading as a deletion on the TV.
	e.lib.tvMu.Lock()
	err := e.lib.deleteFromTV(e.ctx, a.Id, a.TvContentId, true)
	e.lib.tvMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e.drain()
	if got := e.get(a.Id); !got.WantOnTv {
		t.Fatal("vigo's own TV deletion cleared want_on_tv")
	}
	e.sync()
	if got := e.get(a.Id); state(got) != corev1.SyncState_SYNC_STATE_IN_SYNC || got.TvContentId == a.TvContentId {
		t.Errorf("expected a fresh upload, got %v", got)
	}
}

// An unmounted share must never read as anything but an error.
func TestUnreadableRootIsAnError(t *testing.T) {
	e := seeded(t)
	hidden := e.root + ".unmounted"
	os.Rename(e.root, hidden)
	defer os.Rename(hidden, e.root)
	e.pass()
	var lastErr string
	e.lib.pool.QueryRow(e.ctx, `SELECT last_error FROM sources WHERE id = 'art'`).Scan(&lastErr)
	if lastErr == "" {
		t.Error("no error recorded")
	}
	if testutil.ToFloat64(e.m.SourceSyncErrors.WithLabelValues("art")) != 1 {
		t.Error("error not counted")
	}
	os.Rename(hidden, e.root)
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		if a := e.byPath(n + ".jpg"); state(a) != corev1.SyncState_SYNC_STATE_IN_SYNC {
			t.Errorf("%s.jpg changed by a failed scan: %v", n, a)
		}
	}
}

func TestTVUnavailableKeepsPending(t *testing.T) {
	e := seeded(t)
	e.writeImage("later.jpg", 64, 36, 8)
	e.pass()
	later := e.byPath("later.jpg")
	removed := e.byPath("f.jpg")
	e.want(true, later.Id)
	e.want(false, removed.Id)
	e.setReachable(false)
	if err := e.sync(); !errors.Is(err, errTVUnavailable) {
		t.Errorf("sync with the TV away: %v", err)
	}
	if a := e.get(later.Id); state(a) != corev1.SyncState_SYNC_STATE_PENDING_UPLOAD || a.SyncError != "" {
		t.Fatalf("wanted while the TV is away: %v", a)
	}
	if a := e.get(removed.Id); state(a) != corev1.SyncState_SYNC_STATE_PENDING_DELETE || a.SyncError != "" {
		t.Fatalf("unwanted while the TV is away: %v", a)
	}
	e.setReachable(true)
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	if a := e.get(later.Id); state(a) != corev1.SyncState_SYNC_STATE_IN_SYNC {
		t.Errorf("after the TV returned: %v", a)
	}
	if e.tv.Has(removed.TvContentId) {
		t.Error("pending deletion not sent after the TV returned")
	}
}

func TestDeleteTVOnly(t *testing.T) {
	e := newEnv(t)
	if _, err := e.lib.Delete(e.ctx, "tv:SAM-S2701"); !errors.Is(err, ErrInvalid) {
		t.Errorf("deleting Art Store content: %v", err)
	}
	if _, err := e.lib.Delete(e.ctx, "tv:MY_F0001"); err != nil {
		t.Errorf("deleting an other TV upload: %v", err)
	}
	if e.tv.Has("MY_F0001") {
		t.Error("other TV upload still on the TV")
	}
	e.drain()
	if _, ok := e.artworks()["tv:MY_F0001"]; ok {
		t.Error("deleted TV-only artwork still listed")
	}
}

func (e *env) stage(data []byte) *corev1.StagedPhoto {
	e.t.Helper()
	p, err := e.lib.Stage(e.ctx, data, hashHex(data))
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestStagingAndImport(t *testing.T) {
	e := newEnv(t)
	e.writeImage("existing.jpg", 64, 36, 1)
	e.pass()
	existing := e.byPath("existing.jpg")

	// The hash must match, and duplicates are not staged.
	one := jpegOf(160, 120, 2)
	if _, err := e.lib.Stage(e.ctx, one, strings.Repeat("0", 64)); !errors.Is(err, ErrInvalid) {
		t.Errorf("wrong hash: %v", err)
	}
	if _, err := e.lib.Stage(e.ctx, []byte("text"), hashHex([]byte("text"))); !errors.Is(err, ErrInvalid) {
		t.Errorf("not an image: %v", err)
	}
	dup := e.stage(jpegOf(64, 36, 1))
	if dup.StagingId != "" || dup.Existing == nil || dup.Existing.Id != existing.Id {
		t.Errorf("duplicate staged: %v", dup)
	}
	got, err := e.lib.CheckImports(e.ctx, []string{strings.TrimPrefix(existing.Id, "sha256:"), hashHex(one)})
	if err != nil || len(got) != 1 || got[strings.TrimPrefix(existing.Id, "sha256:")] == nil {
		t.Errorf("CheckImports = %v, %v", got, err)
	}

	s1 := e.stage(one)
	s2 := e.stage(jpegOf(64, 36, 3))
	s3 := e.stage(jpegOf(64, 36, 4))
	if s1.StagingId == "" || s1.Width != 160 || s1.Height != 120 {
		t.Fatalf("staged = %v", s1)
	}
	// The preview is made when staging, and one staged without it, by an
	// older vigo-core, gets it when asked for.
	preview := func(id string) []byte {
		t.Helper()
		f, err := e.lib.StagedPreview(e.ctx, id)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		return b
	}
	if _, err := os.Stat(filepath.Join(e.staging, s1.StagingId+stagedPreviewExt)); err != nil {
		t.Errorf("no preview made when staging: %v", err)
	}
	if b := preview(s1.StagingId); !bytes.HasPrefix(b, []byte{0xFF, 0xD8}) {
		t.Error("preview is not a JPEG")
	}
	os.Remove(filepath.Join(e.staging, s2.StagingId+stagedPreviewExt))
	if b := preview(s2.StagingId); !bytes.HasPrefix(b, []byte{0xFF, 0xD8}) {
		t.Error("missing preview not made")
	}
	if _, err := e.lib.StagedPreview(e.ctx, "0123456789abcdef0123456789abcdef"); !errors.Is(err, ErrNotFound) {
		t.Errorf("preview of an unknown id: %v", err)
	}
	if _, err := e.lib.SetTitle(e.ctx, existing.Id, "Lake"); err != nil {
		t.Fatal(err)
	}

	// Titles in use, repeated in the request, or equal to a name: nothing
	// is imported.
	for _, titles := range [][3]string{{"lake", "", ""}, {"Sun", "sun", ""}, {"", "", strings.ToLower(existing.Name)}} {
		_, err := e.lib.ImportStaged(e.ctx, []*corev1.ImportStagedItem{
			{StagingId: s1.StagingId, Title: titles[0]},
			{StagingId: s2.StagingId, Title: titles[1]},
			{StagingId: s3.StagingId, Title: titles[2]},
		})
		var conflict *StagedConflictError
		if !errors.As(err, &conflict) || !errors.Is(err, ErrExists) || len(conflict.StagingIDs) != 1 {
			t.Errorf("titles %q: %v", titles, err)
		}
	}
	if resp, _ := e.lib.List(e.ctx, &corev1.ListArtworksRequest{SourceId: source.Upload}); resp.Total != 0 {
		t.Fatal("a failed import stored something")
	}

	res, err := e.lib.ImportStaged(e.ctx, []*corev1.ImportStagedItem{
		{StagingId: s1.StagingId, Title: "  Sunset  ", Crop: &corev1.Rect{X: 0, Y: 15, Width: 160, Height: 90}},
		{StagingId: s2.StagingId},
		{StagingId: "0123456789abcdef0123456789abcdef"},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := res[0].Artwork
	if res[0].Err != nil || a.Title != "Sunset" || a.DisplayName != "Sunset" || a.SourceId != source.Upload || a.Width != 160 || a.Height != 90 {
		t.Errorf("imported = %v, %v", a, res[0].Err)
	}
	if a.Id != "sha256:"+hashHex(one) || a.WantOnTv {
		t.Errorf("identity is the hash as received, and new imports are not wanted on the TV: %v", a)
	}
	if b := res[1].Artwork; res[1].Err != nil || b.Title != "" || !strings.HasPrefix(b.DisplayName, "UPLOAD-") {
		t.Errorf("untitled = %v, %v", b, res[1].Err)
	}
	if !errors.Is(res[2].Err, ErrNotFound) {
		t.Errorf("unknown staging id: %v", res[2].Err)
	}
	if _, _, err := e.lib.staging.get(s1.StagingId); !errors.Is(err, ErrNotFound) {
		t.Error("imported photo left in staging")
	}
	if e.sends() != 0 {
		t.Error("an import uploaded to the TV")
	}

	if err := e.lib.DiscardStaged([]string{s3.StagingId, "../etc"}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(e.staging); len(entries) != 0 {
		t.Errorf("staging not empty: %v", entries)
	}

	// Expiry empties it; a new leader keeps what was staged.
	s4 := e.stage(jpegOf(64, 36, 7))
	old := time.Now().Add(-8 * 24 * time.Hour)
	for _, ext := range []string{stagedImageExt, stagedMetaExt, stagedPreviewExt} {
		os.Chtimes(filepath.Join(e.staging, s4.StagingId+ext), old, old)
	}
	s5 := e.stage(jpegOf(64, 36, 8))
	if n, err := e.lib.staging.expire(stagingMaxAge); err != nil || n != 3 {
		t.Errorf("expired %d, %v", n, err)
	}
	if err := e.lib.prepare(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.lib.staging.get(s5.StagingId); err != nil {
		t.Errorf("a new leader dropped a staged photo: %v", err)
	}
}

// A full filesystem makes room by dropping the oldest staged photos, never
// ones staged in the last hour.
func TestStagingFull(t *testing.T) {
	e := newEnv(t)
	const capacity = 8000
	used := func() (n int64) {
		entries, _ := os.ReadDir(e.staging)
		for _, d := range entries {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return n
	}
	e.lib.staging.write = func(file string, data []byte) error {
		if used()+int64(len(data)) > capacity {
			return &fs.PathError{Op: "write", Path: file, Err: syscall.ENOSPC}
		}
		return writeAtomic(file, data)
	}
	age := func(id string, d time.Duration) {
		at := time.Now().Add(-d)
		for _, ext := range []string{stagedImageExt, stagedMetaExt, stagedPreviewExt} {
			os.Chtimes(filepath.Join(e.staging, id+ext), at, at)
		}
	}
	img := func(seed int) []byte {
		b := jpegOf(64, 36, seed)
		if len(b) > capacity/8 {
			t.Fatalf("test image of %d bytes is too large", len(b))
		}
		return b
	}
	// Stage until it is full of recent photos: then nothing is dropped and
	// the upload is refused, leaving no files behind.
	var ids []string
	var refused []byte
	for i := range 20 {
		data := img(10 + i)
		p, err := e.lib.Stage(e.ctx, data, hashHex(data))
		if errors.Is(err, ErrFull) {
			refused = data
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.StagingId)
	}
	if refused == nil || len(ids) < 3 {
		t.Fatalf("staged %d, refused %v", len(ids), refused != nil)
	}
	for _, id := range ids {
		if _, _, err := e.lib.staging.get(id); err != nil {
			t.Fatalf("a recent photo was dropped: %v", err)
		}
	}
	if entries, _ := os.ReadDir(e.staging); len(entries) != 3*len(ids) {
		t.Errorf("a refused upload left files: %d entries", len(entries))
	}
	// The oldest go first, only as many as needed.
	age(ids[0], 3*time.Hour)
	age(ids[1], 2*time.Hour)
	s := e.stage(refused)
	if _, _, err := e.lib.staging.get(ids[0]); !errors.Is(err, ErrNotFound) {
		t.Errorf("oldest photo kept: %v", err)
	}
	for _, id := range append(ids[2:], s.StagingId) {
		if _, _, err := e.lib.staging.get(id); err != nil {
			t.Errorf("photo %s dropped: %v", id, err)
		}
	}
}

func TestTitles(t *testing.T) {
	e := newEnv(t)
	e.writeImage("a.jpg", 64, 36, 1)
	e.writeImage("b.jpg", 64, 36, 2)
	e.pass()
	a, b := e.byPath("a.jpg"), e.byPath("b.jpg")

	got, err := e.lib.SetTitle(e.ctx, a.Id, "  Morning Fog ")
	if err != nil || got.Title != "Morning Fog" || got.DisplayName != "Morning Fog" {
		t.Fatalf("SetTitle = %v, %v", got, err)
	}
	if _, err := e.lib.SetTitle(e.ctx, b.Id, "morning fog"); !errors.Is(err, ErrExists) {
		t.Errorf("title in use, other case: %v", err)
	}
	if _, err := e.lib.SetTitle(e.ctx, b.Id, "sam-s2701"); !errors.Is(err, ErrExists) {
		t.Errorf("another artwork's name: %v", err)
	}
	if _, err := e.lib.SetTitle(e.ctx, a.Id, "MORNING FOG"); err != nil {
		t.Errorf("its own title in another case: %v", err)
	}
	if _, err := e.lib.SetTitle(e.ctx, "tv:SAM-S2701", "Water Lilies"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Art Store title: %v", err)
	}
	resp, _ := e.lib.List(e.ctx, &corev1.ListArtworksRequest{Query: "fog"})
	if resp.Total != 1 {
		t.Errorf("search by title found %d", resp.Total)
	}
	resp, _ = e.lib.List(e.ctx, &corev1.ListArtworksRequest{Query: strings.ToLower(b.Name)})
	if resp.Total != 1 {
		t.Errorf("search by name found %d", resp.Total)
	}
	got, err = e.lib.SetTitle(e.ctx, a.Id, "")
	if err != nil || got.Title != "" || got.DisplayName != a.Name {
		t.Errorf("cleared = %v, %v", got, err)
	}
	if _, err := e.lib.SetTitle(e.ctx, b.Id, "Morning Fog"); err != nil {
		t.Errorf("a cleared title is free again: %v", err)
	}
}

func TestCrop(t *testing.T) {
	e := seeded(t)
	m := image.NewRGBA(image.Rect(0, 0, 400, 300))
	for i := range m.Pix {
		m.Pix[i] = byte(i)
	}
	var buf bytes.Buffer
	png.Encode(&buf, m)
	os.WriteFile(filepath.Join(e.root, "t43.png"), buf.Bytes(), 0o644)
	e.pass()
	a := e.byPath("t43.png")
	if !hasTag(a, "issue/aspect-ratio") {
		t.Fatalf("4:3 = %v", a)
	}
	e.lib.SetTitle(e.ctx, a.Id, "Square-ish")
	e.lib.UpdateTags(e.ctx, a.Id, []string{"keep"}, nil)
	e.lib.SetVigoSlideshowMembership(e.ctx, []string{a.Id}, true)
	e.want(true, a.Id)
	e.sync()
	a = e.get(a.Id)

	cropped, err := e.lib.Crop(e.ctx, a.Id, &corev1.Rect{X: 0, Y: 37, Width: 400, Height: 225})
	if err != nil {
		t.Fatal(err)
	}
	if cropped.Id == a.Id || cropped.Height != 225 || cropped.Title != "Square-ish" || !cropped.WantOnTv ||
		cropped.SourceId != "art" || cropped.VigoSlideshowPosition != a.VigoSlideshowPosition || !hasTag(cropped, "keep") || hasTag(cropped, "issue/aspect-ratio") {
		t.Errorf("cropped = %v", cropped)
	}
	data, _ := storedImage(e.ctx, e.lib.pool, cropped.Id)
	if !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Error("PNG crop not stored as PNG")
	}
	if old := e.get(a.Id); old == nil || !old.Deleted || old.Title != "" || old.VigoSlideshowPosition != 0 {
		t.Errorf("original = %v", old)
	}
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	if e.tv.Has(a.TvContentId) || !e.get(cropped.Id).OnTv || e.get(a.Id) != nil {
		t.Error("the sync did not replace the TV copy")
	}
	if !e.fileExists("t43.png") {
		t.Error("cropping touched the source")
	}
	if _, err := e.lib.Crop(e.ctx, "tv:SAM-S2701", &corev1.Rect{Width: 1, Height: 1}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("cropping a TV-only artwork: %v", err)
	}
}

func TestSources(t *testing.T) {
	e := newEnvWith(t, envOptions{sources: []string{"art-store=false", "file://" + t.TempDir() + "?id=off=false"}})
	e.writeImage("a.jpg", 64, 36, 1)
	e.pass()
	s1 := e.stage(jpegOf(64, 36, 2))
	if _, err := e.lib.ImportStaged(e.ctx, []*corev1.ImportStagedItem{{StagingId: s1.StagingId}}); err != nil {
		t.Fatal(err)
	}
	srcs, err := e.lib.ListSources(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range srcs {
		ids = append(ids, fmt.Sprintf("%s:%d", s.Id, s.ArtworkCount))
	}
	if !slices.Equal(ids, []string{"upload:1", "art:1", "tv:2"}) {
		t.Errorf("sources = %v", ids)
	}
	resp, _ := e.lib.List(e.ctx, &corev1.ListArtworksRequest{PageSize: 500})
	for _, a := range resp.Artworks {
		if a.SourceId == source.ArtStore {
			t.Errorf("disabled Art Store listed: %v", a.Id)
		}
	}
	if resp.Total != 4 {
		t.Errorf("listed %d", resp.Total)
	}
	for src, want := range map[string]int32{"upload": 1, "art": 1, "tv": 2, "art-store": 0, "off": 0, "nope": 0} {
		resp, _ := e.lib.List(e.ctx, &corev1.ListArtworksRequest{SourceId: src})
		if resp.Total != want {
			t.Errorf("source %s: %d, want %d", src, resp.Total, want)
		}
	}
	// Disabled Art Store thumbnails are not downloaded.
	jobs, _ := e.lib.dueThumbJobs(e.ctx, nil)
	for _, j := range jobs {
		if strings.HasPrefix(j.id, "tv:SAM") {
			t.Errorf("thumbnail job for disabled Art Store item %s", j.id)
		}
	}
}

func TestQueries(t *testing.T) {
	e := newEnv(t)
	names := []string{"2023/fog.jpg", "2024/snow_day.jpg", "2024/sun.jpg", "2024/dec/eve.jpg", "misc/x.jpg", "misc/y.jpg", "root.jpg"}
	for i, n := range names {
		e.writeImage(n, 64, 36, i+1)
	}
	e.pass()

	snow := e.byPath("2024/snow_day.jpg")
	if _, err := e.lib.UpdateTags(e.ctx, snow.Id, []string{"favourite", " Winter "}, nil); err != nil {
		t.Fatal(err)
	}
	e.lib.SetTitle(e.ctx, snow.Id, "Snow_Day 100%")
	for _, bad := range [][2][]string{{{"folder/x"}, nil}, {nil, {"status/on-tv"}}, {{""}, nil}} {
		if _, err := e.lib.UpdateTags(e.ctx, snow.Id, bad[0], bad[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("UpdateTags(%v): %v", bad, err)
		}
	}

	count := func(req *corev1.ListArtworksRequest) int {
		t.Helper()
		resp, err := e.lib.List(e.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return int(resp.Total)
	}
	tests := []struct {
		name string
		req  *corev1.ListArtworksRequest
		want int
	}{
		{"the file source", &corev1.ListArtworksRequest{SourceId: "art"}, 7},
		{"exact folder", &corev1.ListArtworksRequest{Tags: []string{"folder/2024"}}, 2},
		{"folder prefix", &corev1.ListArtworksRequest{Tags: []string{"folder/2024/"}}, 1},
		{"any folder", &corev1.ListArtworksRequest{Tags: []string{"folder/"}}, 6},
		{"two tags", &corev1.ListArtworksRequest{Tags: []string{"folder/2024", "favourite"}}, 1},
		{"user tag", &corev1.ListArtworksRequest{Tags: []string{"Winter"}}, 1},
		{"search title", &corev1.ListArtworksRequest{Query: "SNOW"}, 1},
		{"search underscore literally", &corev1.ListArtworksRequest{Query: "w_d"}, 1},
		{"search percent literally", &corev1.ListArtworksRequest{Query: "100%"}, 1},
		{"file names are not searched", &corev1.ListArtworksRequest{Query: "fog"}, 0},
		{"search tag", &corev1.ListArtworksRequest{Query: "favour"}, 1},
		{"search name prefix", &corev1.ListArtworksRequest{Query: "upload-"}, 7},
		{"search content id", &corev1.ListArtworksRequest{Query: "sam-s270"}, 7},
		{"art store", &corev1.ListArtworksRequest{SourceId: "art-store"}, 8},
		{"other TV uploads", &corev1.ListArtworksRequest{SourceId: "tv"}, 2},
		{"not on the TV", &corev1.ListArtworksRequest{SourceId: "art", Tags: []string{"status/on-tv"}}, 0},
		{"nothing", &corev1.ListArtworksRequest{Query: "zzz"}, 0},
		{"origin sources", &corev1.ListArtworksRequest{Origin: corev1.ArtworkOrigin_ARTWORK_ORIGIN_SOURCES}, 7},
		{"origin TV only", &corev1.ListArtworksRequest{Origin: corev1.ArtworkOrigin_ARTWORK_ORIGIN_TV_ONLY}, 10},
		{"everything", &corev1.ListArtworksRequest{}, 17},
	}
	for _, tt := range tests {
		if got := count(tt.req); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}

	var seen []string
	token := ""
	for page := 0; ; page++ {
		resp, err := e.lib.List(e.ctx, &corev1.ListArtworksRequest{SourceId: "art", PageSize: 3, PageToken: token})
		if err != nil {
			t.Fatal(err)
		}
		if resp.Total != 7 || len(resp.Artworks) > 3 {
			t.Fatalf("page %d: total %d, %d items", page, resp.Total, len(resp.Artworks))
		}
		for _, a := range resp.Artworks {
			seen = append(seen, a.Id)
		}
		if token = resp.NextPageToken; token == "" {
			break
		}
	}
	slices.Sort(seen)
	if len(slices.Compact(seen)) != 7 {
		t.Errorf("paging returned %d distinct artworks, want 7", len(seen))
	}
	if _, err := e.lib.List(e.ctx, &corev1.ListArtworksRequest{PageToken: "garbage!"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad token: %v", err)
	}

	tags, err := e.lib.ListTags(e.ctx, "folder/", "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int32{}
	for _, tc := range tags {
		got[tc.Tag.Name] = tc.Count
	}
	want := map[string]int32{"folder/2023": 1, "folder/2024": 2, "folder/2024/dec": 1, "folder/misc": 2}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
	if tags, _ := e.lib.ListTags(e.ctx, "folder/", "art-store"); len(tags) != 0 {
		t.Errorf("folder tags in the Art Store: %v", tags)
	}
	all, _ := e.lib.ListTags(e.ctx, "", "")
	if !slices.ContainsFunc(all, func(tc *corev1.TagCount) bool {
		return tc.Tag.Name == "favourite" && tc.Tag.Origin == corev1.TagOrigin_TAG_ORIGIN_USER
	}) {
		t.Error("user tag not listed as user")
	}
}

// TestRealSizePipeline runs the TV upload at 3840x2160 end to end, and
// checks that tv_size_bytes is the size actually uploaded.
func TestRealSizePipeline(t *testing.T) {
	var prepared []int
	var mu sync.Mutex
	e := newEnvWith(t, envOptions{prepare: func(r io.Reader, fit imageprep.Fit) ([]byte, error) {
		out, err := imageprep.Prepare(r, fit)
		if err == nil {
			w, h, _, _ := imageprep.Probe(out)
			mu.Lock()
			prepared = append(prepared, w, h)
			mu.Unlock()
		}
		return out, err
	}})
	e.writeImage("winter.jpg", 64, 36, 1)
	e.pass()
	a := e.byPath("winter.jpg")
	e.want(true, a.Id)
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	got := e.get(a.Id)
	var uploaded int64
	e.lib.pool.QueryRow(e.ctx, `SELECT bytes FROM uploads WHERE content_id = $1`, got.TvContentId).Scan(&uploaded)
	if uploaded == 0 || uploaded != a.TvSizeBytes || got.TvSizeBytes != uploaded {
		t.Errorf("tv_size_bytes %d, uploaded %d", a.TvSizeBytes, uploaded)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prepared) < 4 || prepared[2] != imageprep.Width || prepared[3] != imageprep.Height {
		t.Errorf("uploads were prepared at %v, want 3840x2160", prepared)
	}
}

// TestFakeTVRestoredAcrossRestart covers --fake-tv development: a new fake
// TV restored from the database must not look like deletions.
func TestFakeTVRestoredAcrossRestart(t *testing.T) {
	e := seeded(t)
	items, err := LoadTVContent(e.ctx, e.lib.pool)
	if err != nil {
		t.Fatal(err)
	}
	restored := fake.New()
	restored.Restore(items)
	for _, a := range e.artworks() {
		if a.TvContentId != "" && !restored.Has(a.TvContentId) {
			t.Errorf("%s missing from the restored TV", a.TvContentId)
		}
	}

	st := tv.NewMemoryStore()
	st.SetToken(e.ctx, fake.Token, "vigo")
	svc, err := tv.New(tv.Options{Defaults: tv.Config{Host: "tv.test"}, Store: st, NewClient: restored.Client, PollInterval: time.Hour, ReconnectMin: 5 * time.Millisecond, Prepare: smallPrepare})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() { svc.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for svc.Status().Connection != corev1.ConnectionState_CONNECTION_STATE_CONNECTED {
		time.Sleep(5 * time.Millisecond)
	}
	e.lib.o.TV = svc
	for range 3 {
		if err := e.lib.refreshMirror(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		if a := e.byPath(n + ".jpg"); state(a) != corev1.SyncState_SYNC_STATE_IN_SYNC {
			t.Errorf("%s.jpg after restart: %v", n, a)
		}
	}
	art, err := svc.Upload(e.ctx, bytes.NewReader(jpegOf(32, 18, 1)), imageprep.FitPad, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range e.artworks() {
		if a.TvContentId == art.ContentId && a.Id != "tv:"+art.ContentId {
			t.Errorf("restored TV reused content id %s", art.ContentId)
		}
	}
}

// Files mid-write elsewhere can be empty or truncated: they are skipped,
// never errors.
func TestEmptyAndUndecodableFilesAreSkipped(t *testing.T) {
	e := newEnv(t)
	e.writeImage("a.jpg", 64, 36, 1)
	e.pass()
	a := e.byPath("a.jpg")
	os.WriteFile(filepath.Join(e.root, "reserved.jpg"), nil, 0o644)
	os.WriteFile(filepath.Join(e.root, "partial.jpg"), []byte{0xFF, 0xD8, 0xFF}, 0o644)
	os.WriteFile(filepath.Join(e.root, "a.jpg"), nil, 0o644)
	e.pass()
	var lastErr string
	e.lib.pool.QueryRow(e.ctx, `SELECT last_error FROM sources WHERE id = 'art'`).Scan(&lastErr)
	if lastErr != "" {
		t.Errorf("last_error = %q", lastErr)
	}
	if e.byPath("reserved.jpg") != nil || e.byPath("partial.jpg") != nil {
		t.Error("an incomplete file was imported")
	}
	if got := e.byPath("a.jpg"); got == nil || got.Id != a.Id {
		t.Errorf("a.jpg emptied mid-write was treated as changed: %v", got)
	}
}

// The library mirrors the TV before it reports itself running, so a fresh
// database does not briefly show no TV artworks.
func TestTVArtworksIndexedBeforeServing(t *testing.T) {
	e := newEnv(t)
	a, err := e.lib.Get(e.ctx, "tv:SAM-S2701")
	if err != nil {
		t.Fatalf("TV-only artwork missing right after start: %v", err)
	}
	if a.SourceId != source.ArtStore || a.Name != "SAM-S2701" || a.DisplayName != "SAM-S2701" || state(a) != corev1.SyncState_SYNC_STATE_TV_ONLY {
		t.Errorf("Art Store item = %v", a)
	}
	if up := e.get("tv:MY_F0001"); up == nil || up.SourceId != source.TV {
		t.Errorf("other TV upload = %v", up)
	}
}

// Readers never see an existing artwork disappear while mirror passes,
// imports and syncs run concurrently.
func TestIndexStaysConsistentDuringSync(t *testing.T) {
	e := seeded(t)
	before := e.artworks()
	ctx, cancel := context.WithCancel(e.ctx)
	var wg sync.WaitGroup
	var failures []string
	var mu sync.Mutex
	wg.Go(func() {
		for ctx.Err() == nil {
			resp, err := e.lib.List(context.Background(), &corev1.ListArtworksRequest{IncludeDeleting: true, PageSize: 500})
			if err != nil {
				continue
			}
			seen := map[string]bool{}
			for _, a := range resp.Artworks {
				seen[a.Id] = true
			}
			for id := range before {
				if !seen[id] {
					mu.Lock()
					failures = append(failures, id)
					mu.Unlock()
				}
			}
		}
	})
	for i := range 4 {
		e.writeImage(fmt.Sprintf("new%d.jpg", i), 64, 36, 20+i)
		e.pass()
		e.want(true, e.byPath(fmt.Sprintf("new%d.jpg", i)).Id)
		e.sync()
	}
	cancel()
	wg.Wait()
	if len(failures) > 0 {
		t.Errorf("artworks vanished from the index during sync, e.g. %v (%d sightings)", failures[0], len(failures))
	}
}
