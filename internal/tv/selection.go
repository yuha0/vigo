package tv

import (
	"context"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/samsung"
)

// Selection tracking.
//
// The TV is the only record of the selected artwork (docs/tv-api.md §5
// "Selecting artwork"). get_current_artwork is read whenever the art state is
// refreshed, and image_selected events, which the TV sends for every change
// including its own (entering Art Mode, a slideshow step, the remote, a
// phone), replace it in between. vigo keeps no copy of its own.

// refreshSelected reads get_current_artwork.
func (s *Service) refreshSelected(ctx context.Context, conn samsung.ArtConn) {
	cur, err := call(s, ctx, "get_current_artwork", s.opts.RequestTimeout, conn.CurrentArtwork)
	if err != nil || cur.ContentID == "" {
		return
	}
	s.setSelected(&corev1.SelectedArt{ContentId: cur.ContentID, MatteId: cur.MatteID, PortraitMatteId: cur.PortraitMatteID})
}

// selected records a selection reported by an image_selected event or a
// select_image reply. Empty mattes keep the known ones for the same id.
func (s *Service) selected(sel *corev1.SelectedArt) {
	if sel.ContentId == "" {
		return
	}
	s.mu.Lock()
	if old := s.st.selected; old != nil && old.ContentId == sel.ContentId && sel.MatteId == "" && sel.PortraitMatteId == "" {
		sel.MatteId, sel.PortraitMatteId = old.MatteId, old.PortraitMatteId
	}
	s.mu.Unlock()
	s.setSelected(sel)
}

// setSelected publishes sel and announces it when it changed.
func (s *Service) setSelected(sel *corev1.SelectedArt) {
	changed := false
	s.update(func(st *state) {
		if st.selected == nil || st.selected.ContentId != sel.ContentId ||
			st.selected.MatteId != sel.MatteId || st.selected.PortraitMatteId != sel.PortraitMatteId {
			st.selected = sel
			changed = true
		}
	})
	if changed {
		s.emit(&corev1.WatchEventsResponse{Event: &corev1.WatchEventsResponse_ArtSelected{ArtSelected: sel}})
	}
}

// selectedID returns the selected content id, or "" before the TV was read.
func (s *Service) selectedID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.selected.GetContentId()
}
