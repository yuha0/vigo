package library

import (
	"errors"
	"slices"
	"testing"
	"time"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/samsung"
)

// positions returns vigo slideshow's artwork ids in play order, checking the
// positions are 1..n.
func positions(t *testing.T, e *env) []string {
	t.Helper()
	arts, err := e.lib.ListVigoSlideshow(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, a := range arts {
		if a.VigoSlideshowPosition != int32(i+1) || !hasTag(a, tagVigoSlideshow) {
			t.Errorf("%s at index %d has position %d, tags %v", a.Id, i, a.VigoSlideshowPosition, a.Tags)
		}
		ids = append(ids, a.Id)
	}
	return ids
}

func TestVigoSlideshowMembership(t *testing.T) {
	e := newEnv(t)
	e.writeImage("a.jpg", 64, 36, 1)
	e.writeImage("b.jpg", 400, 300, 2)
	e.writeImage("c.jpg", 64, 36, 3)
	e.pass()
	a, b, c := e.byPath("a.jpg"), e.byPath("b.jpg"), e.byPath("c.jpg")
	// The playlist holds what is on the TV.
	e.want(true, a.Id, b.Id, c.Id)
	if err := e.sync(); err != nil {
		t.Fatal(err)
	}
	a, b, c = e.get(a.Id), e.get(b.Id), e.get(c.Id)

	errs, err := e.lib.SetVigoSlideshowMembership(e.ctx, []string{b.Id, "tv:SAM-S2702", a.Id, "nope"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if errs[0] != nil || errs[1] != nil || errs[2] != nil || !errors.Is(errs[3], ErrNotFound) {
		t.Errorf("outcomes = %v", errs)
	}
	// Adding again keeps the place; adding appends.
	e.lib.SetVigoSlideshowMembership(e.ctx, []string{b.Id, c.Id}, true)
	if got, want := positions(t, e), []string{b.Id, "tv:SAM-S2702", a.Id, c.Id}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	ids, err := e.lib.SlideshowContentIDs(e.ctx)
	if want := []string{b.TvContentId, "SAM-S2702", a.TvContentId, c.TvContentId}; err != nil || !slices.Equal(ids, want) {
		t.Errorf("playlist = %v, %v; want %v", ids, err, want)
	}
	if resp, _ := e.lib.List(e.ctx, &corev1.ListArtworksRequest{Tags: []string{tagVigoSlideshow}}); resp.Total != 4 {
		t.Errorf("tag filter: %d", resp.Total)
	}

	// Removing closes the gap.
	e.lib.SetVigoSlideshowMembership(e.ctx, []string{"tv:SAM-S2702"}, false)
	if got, _ := e.lib.Get(e.ctx, "tv:SAM-S2702"); hasTag(got, tagVigoSlideshow) || got.VigoSlideshowPosition != 0 {
		t.Error("still a member after removal")
	}
	if got, want := positions(t, e), []string{b.Id, a.Id, c.Id}; !slices.Equal(got, want) {
		t.Errorf("after removal = %v, want %v", got, want)
	}

	// A cropped artwork takes its original's place.
	cropped, err := e.lib.Crop(e.ctx, b.Id, &corev1.Rect{X: 0, Y: 37, Width: 400, Height: 225})
	if err != nil {
		t.Fatal(err)
	}
	if cropped.VigoSlideshowPosition != 1 {
		t.Errorf("cropped artwork at %d, want 1", cropped.VigoSlideshowPosition)
	}
	e.sync()
	if got, want := positions(t, e), []string{cropped.Id, a.Id, c.Id}; !slices.Equal(got, want) {
		t.Errorf("after the crop = %v, want %v", got, want)
	}

	// A deleted artwork leaves, and the rest close up.
	if _, err := e.lib.Delete(e.ctx, a.Id); err != nil {
		t.Fatal(err)
	}
	if got, want := positions(t, e), []string{cropped.Id, c.Id}; !slices.Equal(got, want) {
		t.Errorf("after deleting a = %v, want %v", got, want)
	}
}

func TestSaveVigoSlideshow(t *testing.T) {
	e := newEnv(t)
	e.writeImage("a.jpg", 64, 36, 1)
	e.writeImage("b.jpg", 64, 36, 2)
	e.writeImage("c.jpg", 64, 36, 3)
	e.pass()
	a, b, c := e.byPath("a.jpg").Id, e.byPath("b.jpg").Id, e.byPath("c.jpg").Id
	e.lib.SetVigoSlideshowMembership(e.ctx, []string{a, b, c}, true)

	// Reorder, drop one, add one, in one step.
	got, err := e.lib.SaveVigoSlideshow(e.ctx, []string{c, "tv:SAM-S2702", a}, []string{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Id != c {
		t.Errorf("saved = %v", got)
	}
	if order, want := positions(t, e), []string{c, "tv:SAM-S2702", a}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	if bb, _ := e.lib.Get(e.ctx, b); bb.VigoSlideshowPosition != 0 || hasTag(bb, tagVigoSlideshow) {
		t.Error("b is still a member")
	}

	// Started from a stale list: nothing is saved.
	if _, err := e.lib.SaveVigoSlideshow(e.ctx, []string{a, c}, []string{a, b, c}); !errors.Is(err, ErrConflict) {
		t.Errorf("stale save: %v, want ErrConflict", err)
	}
	// An artwork deleted since it was listed.
	if _, err := e.lib.SaveVigoSlideshow(e.ctx, []string{"nope", c}, []string{c, "tv:SAM-S2702", a}); !errors.Is(err, ErrConflict) {
		t.Errorf("deleted artwork: %v, want ErrConflict", err)
	}
	if _, err := e.lib.SaveVigoSlideshow(e.ctx, []string{a, a}, []string{c, "tv:SAM-S2702", a}); !errors.Is(err, ErrInvalid) {
		t.Errorf("duplicate: %v, want ErrInvalid", err)
	}
	if order, want := positions(t, e), []string{c, "tv:SAM-S2702", a}; !slices.Equal(order, want) {
		t.Errorf("failed saves changed the order: %v", order)
	}

	// Empty clears it.
	if _, err := e.lib.SaveVigoSlideshow(e.ctx, nil, []string{c, "tv:SAM-S2702", a}); err != nil {
		t.Fatal(err)
	}
	if order := positions(t, e); len(order) != 0 {
		t.Errorf("not cleared: %v", order)
	}
}

func TestSetFavourite(t *testing.T) {
	e := newEnv(t)
	e.lib.refreshMirror(e.ctx)
	errs, err := e.lib.SetFavourite(e.ctx, []string{"tv:SAM-S2702", "tv:MY_F0001", "nope"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var tvErr *samsung.TVError
	if errs[0] != nil || !errors.As(errs[1], &tvErr) || !errors.Is(errs[2], ErrNotFound) {
		t.Errorf("outcomes = %v", errs)
	}
	// Shown as soon as the TV accepts it, before the next listing.
	if got, _ := e.lib.Get(e.ctx, "tv:SAM-S2702"); !hasTag(got, "tv-category/"+favouritesCategory) {
		t.Errorf("favourite not mirrored: %v", got.Tags)
	}
	_, events, cancel := e.svc.Subscribe()
	defer cancel()
	if _, err := e.lib.SetFavourite(e.ctx, []string{"tv:SAM-S2702"}, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.lib.Get(e.ctx, "tv:SAM-S2702"); hasTag(got, "tv-category/"+favouritesCategory) {
		t.Error("favourite kept after removal")
	}
	waitLibraryChanged(t, events, "tv:SAM-S2702")
	e.lib.refreshMirror(e.ctx)
	if got, _ := e.lib.Get(e.ctx, "tv:SAM-S2702"); hasTag(got, "tv-category/"+favouritesCategory) {
		t.Error("the listing brought the favourite back")
	}
}

// A Favourites change made elsewhere, e.g. on the TV, reaches the web UI
// with the next listing.
func TestListingAnnouncesCategoryChange(t *testing.T) {
	e := newEnv(t)
	e.lib.refreshMirror(e.ctx)
	_, events, cancel := e.svc.Subscribe()
	defer cancel()
	if err := e.svc.SetFavourite(e.ctx, "SAM-S2702", true); err != nil {
		t.Fatal(err)
	}
	e.lib.refreshMirror(e.ctx)
	if got, _ := e.lib.Get(e.ctx, "tv:SAM-S2702"); !hasTag(got, "tv-category/"+favouritesCategory) {
		t.Errorf("favourite not mirrored: %v", got.Tags)
	}
	waitLibraryChanged(t, events, "tv:SAM-S2702")
}

func waitLibraryChanged(t *testing.T, events <-chan *corev1.WatchEventsResponse, id string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if slices.Contains(ev.GetLibraryChanged().GetArtworkIds(), id) {
				return
			}
		case <-deadline:
			t.Fatalf("no LibraryChanged for %s", id)
		}
	}
}
