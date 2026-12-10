package tv

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"
)

// vigo's slideshow (docs/design.md "Slideshows"): on the leader, vigo selects
// the next of the slideshow's artworks when the interval has passed, only
// while the TV shows art, so it never wakes the panel. The database holds the
// settings and where the order continues; the TV remains the record of what
// is selected.

const vigoSlideshowWarning = "vigo_slideshow"

// Playlist provides the artworks of vigo's slideshow.
type Playlist interface {
	// SlideshowContentIDs returns the content ids of the slideshow's artworks
	// that are on the TV, in slideshow order.
	SlideshowContentIDs(ctx context.Context) ([]string, error)
}

// SetPlaylist installs p; nil removes it.
func (s *Service) SetPlaylist(p Playlist) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.playlist = p
}

// VigoSlideshowChanged tells the service that the slideshow's artworks
// changed.
func (s *Service) VigoSlideshowChanged() { s.signal(s.slideKick) }

func (s *Service) vigoSlideshow() VigoSlideshow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.vigo
}

// saveVigoSlideshowLocked stores v, then publishes it. Callers hold slideMu.
func (s *Service) saveVigoSlideshowLocked(ctx context.Context, v VigoSlideshow) error {
	if err := s.store.SetVigoSlideshow(ctx, v); err != nil {
		return err
	}
	s.update(func(st *state) { st.vigo = v })
	return nil
}

// stopVigoSlideshowLocked stops vigo's slideshow if it runs. Callers hold
// slideMu.
func (s *Service) stopVigoSlideshowLocked(ctx context.Context, reason string) error {
	v := s.vigoSlideshow()
	if !v.Running {
		return nil
	}
	v.Running = false
	if err := s.saveVigoSlideshowLocked(ctx, v); err != nil {
		return err
	}
	s.clearWarning(vigoSlideshowWarning)
	s.log.Info("vigo's slideshow stopped", "reason", reason)
	return nil
}

func (s *Service) vigoSlideshowLoop(ctx context.Context) {
	t := time.NewTicker(s.opts.SlideshowTick)
	defer t.Stop()
	for {
		s.vigoSlideshowStep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.slideKick:
		}
	}
}

// vigoSlideshowStep counts the slideshow's artworks and shows the next one
// when it is due.
func (s *Service) vigoSlideshowStep(ctx context.Context) {
	s.mu.Lock()
	p := s.playlist
	s.mu.Unlock()
	if p == nil {
		return
	}
	ids, err := p.SlideshowContentIDs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("read vigo's slideshow", "err", err)
		}
		return
	}
	s.update(func(st *state) { st.vigoCount = int32(len(ids)) })

	s.slideMu.Lock()
	defer s.slideMu.Unlock()
	v := s.vigoSlideshow()
	if !v.Running || len(ids) == 0 || !s.Status().GetShowingArt() {
		return
	}
	if time.Now().Before(v.LastChangedAt.Add(time.Duration(v.IntervalMinutes) * time.Minute)) {
		return
	}
	conn, err := s.artConn()
	if err != nil {
		return
	}
	next := nextArtwork(ids, v.LastContentID, s.selectedID(), v.Shuffle, rand.IntN)
	s.powerMu.Lock()
	err = s.selectArt(ctx, conn, next)
	s.powerMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	// A failed artwork is passed over too, so one the TV cannot show does
	// not stop the slideshow.
	v.LastContentID, v.LastChangedAt = next, time.Now()
	if serr := s.saveVigoSlideshowLocked(ctx, v); serr != nil {
		s.log.Error("store vigo's slideshow", "err", serr)
	}
	if err != nil {
		s.log.Warn("vigo's slideshow could not show an artwork", "content_id", next, "err", err)
		s.setWarning(vigoSlideshowWarning, fmt.Sprintf("vigo's slideshow could not show %s: %v", next, err))
		return
	}
	s.clearWarning(vigoSlideshowWarning)
}

// nextArtwork picks the artwork after last in order, or at random among the
// others when shuffling.
func nextArtwork(ids []string, last, current string, shuffle bool, intn func(int) int) string {
	if len(ids) == 1 {
		return ids[0]
	}
	if shuffle {
		others := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == last || id == current })
		if len(others) == 0 {
			others = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == last })
		}
		return others[intn(len(others))]
	}
	return ids[(slices.Index(ids, last)+1)%len(ids)]
}
