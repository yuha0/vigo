package tv

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/samsung"
	"github.com/yuha0/vigo/internal/samsung/fake"
)

type staticPlaylist struct {
	mu  sync.Mutex
	ids []string
}

func (p *staticPlaylist) SlideshowContentIDs(context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ids), nil
}

type contentHook struct {
	mu      sync.Mutex
	changed int
}

func (h *contentHook) TVContentAdded(string)   {}
func (h *contentHook) TVContentDeleted(string) {}
func (h *contentHook) TVRefreshed()            {}
func (h *contentHook) TVContentChanged() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.changed++
}

func (h *contentHook) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changed
}

func withSlideshow(ids ...string) (setup, *staticPlaylist) {
	p := &staticPlaylist{ids: ids}
	return setup{token: fake.Token, run: true, tweak: func(o *Options) { o.SlideshowTick = 10 * time.Millisecond }}, p
}

func slideshowHarness(t *testing.T, ids ...string) (*harness, *staticPlaylist) {
	t.Helper()
	su, p := withSlideshow(ids...)
	h := newHarness(t, su)
	h.svc.SetPlaylist(p)
	h.waitConn(t, corev1.ConnectionState_CONNECTION_STATE_CONNECTED)
	h.waitFor(t, "the slideshow read on connect", func(s *corev1.Status) bool { return s.GetSlideshow().GetNative() != nil })
	return h, p
}

func vigoReq(minutes int32, shuffle bool) *corev1.UpdateSlideshowRequest {
	return &corev1.UpdateSlideshowRequest{Kind: corev1.SlideshowKind_SLIDESHOW_KIND_VIGO, IntervalMinutes: minutes, Shuffle: shuffle}
}

func nativeReq(minutes int32, shuffle bool, src corev1.NativeSlideshowSource) *corev1.UpdateSlideshowRequest {
	return &corev1.UpdateSlideshowRequest{Kind: corev1.SlideshowKind_SLIDESHOW_KIND_NATIVE, IntervalMinutes: minutes, Shuffle: shuffle, Source: src}
}

// makeDue moves vigo's last change back past the interval.
func (h *harness) makeDue() {
	h.svc.update(func(st *state) { st.vigo.LastChangedAt = time.Now().Add(-24 * time.Hour) })
	h.svc.VigoSlideshowChanged()
}

func TestNativeSlideshow(t *testing.T) {
	ctx := context.Background()
	h, _ := slideshowHarness(t)
	ss := h.svc.Status().GetSlideshow()
	if ss.GetKind() != corev1.SlideshowKind_SLIDESHOW_KIND_OFF || !slices.Equal(ss.GetNative().GetIntervalOptions(), nativeIntervals) {
		t.Errorf("on connect: %v", ss)
	}

	st, err := h.svc.UpdateSlideshow(ctx, nativeReq(15, true, corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_UNSPECIFIED))
	if err != nil {
		t.Fatal(err)
	}
	if n := st.GetSlideshow().GetNative(); st.GetSlideshow().GetKind() != corev1.SlideshowKind_SLIDESHOW_KIND_NATIVE ||
		n.GetIntervalMinutes() != 15 || !n.GetShuffle() || n.GetSource() != corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_MY_PHOTOS {
		t.Errorf("after update: %v", st.GetSlideshow())
	}
	if got := h.tv.SlideshowState(); got != (samsung.Slideshow{Value: "15", CategoryID: "MY-C0002", Type: "shuffleslideshow"}) {
		t.Errorf("TV slideshow = %+v", got)
	}

	if _, err := h.svc.UpdateSlideshow(ctx, nativeReq(60, false, corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_FAVOURITES)); err != nil {
		t.Fatal(err)
	}
	if got := h.tv.SlideshowState(); got != (samsung.Slideshow{Value: "60", CategoryID: "MY-C0004", Type: "slideshow"}) {
		t.Errorf("TV slideshow over Favourites = %+v", got)
	}

	if _, err := h.svc.UpdateSlideshow(ctx, nativeReq(30, false, 0)); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("unsupported interval: err = %v", err)
	}

	h.tv.SetSlideshowOutside(samsung.Slideshow{Value: "720", CategoryID: "MY-C0002", Type: "slideshow"})
	h.waitFor(t, "a change made on the TV", func(s *corev1.Status) bool {
		return s.GetSlideshow().GetNative().GetIntervalMinutes() == 720
	})

	off := &corev1.UpdateSlideshowRequest{Kind: corev1.SlideshowKind_SLIDESHOW_KIND_OFF}
	if st, err = h.svc.UpdateSlideshow(ctx, off); err != nil || st.GetSlideshow().GetKind() != corev1.SlideshowKind_SLIDESHOW_KIND_OFF {
		t.Errorf("off: %v, %v", st.GetSlideshow(), err)
	}
	if got := h.tv.SlideshowState().Value; got != "off" {
		t.Errorf("TV slideshow after off = %q", got)
	}
}

func TestVigoSlideshow(t *testing.T) {
	ctx := context.Background()
	h, p := slideshowHarness(t, "SAM-S2702", "SAM-S2703", "MY_F0001")
	h.waitFor(t, "the artworks counted", func(s *corev1.Status) bool { return s.GetSlideshow().GetVigo().GetArtworkCount() == 3 })

	// The native slideshow runs; starting vigo's turns it off.
	if _, err := h.svc.UpdateSlideshow(ctx, nativeReq(15, false, 0)); err != nil {
		t.Fatal(err)
	}
	st, err := h.svc.UpdateSlideshow(ctx, vigoReq(5, false))
	if err != nil {
		t.Fatal(err)
	}
	if st.GetSlideshow().GetKind() != corev1.SlideshowKind_SLIDESHOW_KIND_VIGO {
		t.Errorf("kind = %v", st.GetSlideshow().GetKind())
	}
	if got := h.tv.SlideshowState().Value; got != "off" {
		t.Errorf("the native slideshow kept running: %q", got)
	}

	// The first artwork is due at once, then each interval in order.
	h.waitFor(t, "the first artwork", func(s *corev1.Status) bool { return s.GetSelectedArt().GetContentId() == "SAM-S2702" })
	stored, _ := h.store.VigoSlideshow(ctx)
	if !stored.Running || stored.IntervalMinutes != 5 || stored.LastContentID != "SAM-S2702" || stored.LastChangedAt.IsZero() {
		t.Errorf("stored = %+v", stored)
	}
	next := h.svc.Status().GetSlideshow().GetVigo().GetNextChangeAt().AsTime()
	if d := time.Until(next); d < 4*time.Minute || d > 5*time.Minute {
		t.Errorf("next change in %v, want about 5 minutes", d)
	}
	h.makeDue()
	h.waitFor(t, "the second artwork", func(s *corev1.Status) bool { return s.GetSelectedArt().GetContentId() == "SAM-S2703" })

	// It never wakes the panel: nothing is selected while the TV sleeps.
	h.tv.SetPower(fake.PowerStandby, true)
	h.waitFor(t, "motion-sleep", func(s *corev1.Status) bool { return s.Power == corev1.PowerState_POWER_STATE_STANDBY })
	h.tv.ResetCalls()
	h.makeDue()
	time.Sleep(100 * time.Millisecond)
	if got := commands(h.tv.Calls()); len(got) != 0 {
		t.Errorf("commands while asleep: %q", got)
	}
	h.tv.SetPower(fake.PowerOn, true)
	h.waitFor(t, "the third artwork once awake", func(s *corev1.Status) bool { return s.GetSelectedArt().GetContentId() == "MY_F0001" })

	// An artwork the TV cannot show is passed over, with a warning.
	h.tv.FailNext("select_image", &samsung.TVError{Request: "select_image", Code: "-1"})
	h.makeDue()
	h.waitFor(t, "a warning", func(s *corev1.Status) bool { return len(s.Warnings) == 1 && s.Warnings[0].Code == vigoSlideshowWarning })
	if v, _ := h.store.VigoSlideshow(ctx); v.LastContentID != "SAM-S2702" {
		t.Errorf("failed artwork not passed over: %+v", v)
	}
	h.makeDue()
	h.waitFor(t, "the next artwork clears the warning", func(s *corev1.Status) bool {
		return s.GetSelectedArt().GetContentId() == "SAM-S2703" && len(s.Warnings) == 0
	})

	// Membership changes are counted.
	p.mu.Lock()
	p.ids = p.ids[:1]
	p.mu.Unlock()
	h.svc.VigoSlideshowChanged()
	h.waitFor(t, "the new count", func(s *corev1.Status) bool { return s.GetSlideshow().GetVigo().GetArtworkCount() == 1 })

	if _, err := h.svc.UpdateSlideshow(ctx, vigoReq(7, false)); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("unsupported interval: err = %v", err)
	}
}

// Starting the native slideshow, on vigo or on the TV, stops vigo's: one
// slideshow at a time.
func TestOneSlideshowAtATime(t *testing.T) {
	ctx := context.Background()
	h, _ := slideshowHarness(t, "SAM-S2702", "SAM-S2703")
	if _, err := h.svc.UpdateSlideshow(ctx, vigoReq(60, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.UpdateSlideshow(ctx, nativeReq(3, false, 0)); err != nil {
		t.Fatal(err)
	}
	if v, _ := h.store.VigoSlideshow(ctx); v.Running || v.IntervalMinutes != 60 || !v.Shuffle {
		t.Errorf("vigo's slideshow after choosing native: %+v (settings are kept, it stops)", v)
	}

	if _, err := h.svc.UpdateSlideshow(ctx, vigoReq(60, true)); err != nil {
		t.Fatal(err)
	}
	h.tv.SetSlideshowOutside(samsung.Slideshow{Value: "15", CategoryID: "MY-C0002", Type: "slideshow"})
	h.waitFor(t, "the TV's slideshow wins", func(s *corev1.Status) bool {
		return s.GetSlideshow().GetKind() == corev1.SlideshowKind_SLIDESHOW_KIND_NATIVE && !s.GetSlideshow().GetVigo().GetRunning()
	})
	if v, _ := h.store.VigoSlideshow(ctx); v.Running {
		t.Error("vigo's slideshow still stored as running")
	}
}

// A replica that becomes leader resumes vigo's slideshow from the database.
func TestVigoSlideshowResumes(t *testing.T) {
	su, p := withSlideshow("SAM-S2702", "SAM-S2703")
	last := time.Now().Add(-time.Minute)
	su.before = func(ctx context.Context, st *MemoryStore) {
		st.SetVigoSlideshow(ctx, VigoSlideshow{Running: true, IntervalMinutes: 60, LastContentID: "SAM-S2702", LastChangedAt: last})
	}
	h := newHarness(t, su)
	h.svc.SetPlaylist(p)
	h.waitFor(t, "the stored slideshow", func(s *corev1.Status) bool {
		v := s.GetSlideshow().GetVigo()
		return s.GetSlideshow().GetKind() == corev1.SlideshowKind_SLIDESHOW_KIND_VIGO &&
			v.GetNextChangeAt().AsTime().Equal(last.Add(time.Hour).Truncate(time.Nanosecond))
	})
	time.Sleep(100 * time.Millisecond)
	if slices.Contains(h.tv.Calls(), "select_image:SAM-S2703") {
		t.Error("changed artwork before the interval passed")
	}
}

func TestSetFavourite(t *testing.T) {
	ctx := context.Background()
	h := connected(t)
	hook := &contentHook{}
	h.svc.SetLibraryHook(hook)
	if err := h.svc.SetFavourite(ctx, "SAM-S2702", true); err != nil {
		t.Fatal(err)
	}
	if !h.tv.IsFavourite("SAM-S2702") {
		t.Error("not a favourite on the TV")
	}
	if hook.count() == 0 {
		t.Error("the library was not told")
	}
	var tvErr *samsung.TVError
	if err := h.svc.SetFavourite(ctx, "MY_F0001", true); !errors.As(err, &tvErr) || tvErr.Code != "-7" {
		t.Errorf("upload: err = %v, want the TV's -7", err)
	}
	if err := h.svc.SetFavourite(ctx, "SAM-S2702", false); err != nil || h.tv.IsFavourite("SAM-S2702") {
		t.Errorf("remove: %v", err)
	}
}

func TestNextArtwork(t *testing.T) {
	ids := []string{"a", "b", "c"}
	first := func(int) int { return 0 }
	tests := []struct {
		last, current string
		shuffle       bool
		want          string
	}{
		{"", "", false, "a"},
		{"a", "a", false, "b"},
		{"c", "x", false, "a"},
		{"gone", "x", false, "a"},
		{"a", "b", true, "c"},
		{"a", "", true, "b"},
	}
	for _, tt := range tests {
		if got := nextArtwork(ids, tt.last, tt.current, tt.shuffle, first); got != tt.want {
			t.Errorf("nextArtwork(last %q, current %q, shuffle %v) = %q, want %q", tt.last, tt.current, tt.shuffle, got, tt.want)
		}
	}
	if got := nextArtwork([]string{"only"}, "only", "only", true, first); got != "only" {
		t.Errorf("single artwork: %q", got)
	}
}
