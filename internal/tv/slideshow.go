package tv

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"google.golang.org/protobuf/proto"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/samsung"
)

// The TV's own slideshow (docs/tv-api.md §5 "Slideshow"). vigo runs it over
// My Photos only: the TV never answered a slideshow over Favourites, whose
// artworks are Art Store items.

const (
	slideshowCategory = "MY-C0002"
	slideshowInOrder  = "slideshow"
	slideshowShuffle  = "shuffleslideshow"
	slideshowOff      = "off"
)

// slideshowIntervals are the minutes set_slideshow_status accepts; others
// are refused with error_code -7.
var slideshowIntervals = []int32{3, 15, 60, 720, 1440, 10080}

// slideshowFromTV converts get_slideshow_status. An interval the TV reports
// but vigo does not know is kept, so the UI shows what the TV does.
func slideshowFromTV(s samsung.Slideshow) *corev1.Slideshow {
	out := &corev1.Slideshow{IntervalOptions: slices.Clone(slideshowIntervals)}
	if n, err := strconv.Atoi(s.Value); err == nil && n > 0 {
		out.IntervalMinutes = int32(n)
		out.Shuffle = s.Type == slideshowShuffle
	}
	return out
}

// refreshSlideshow reads get_slideshow_status.
func (s *Service) refreshSlideshow(ctx context.Context, conn samsung.ArtConn) {
	ss, err := call(s, ctx, "get_slideshow_status", s.opts.RequestTimeout, conn.SlideshowStatus)
	if err != nil {
		return
	}
	s.update(func(st *state) { st.slideshow = slideshowFromTV(ss) })
}

// UpdateSlideshow sets the slideshow over My Photos and re-reads it: the TV
// does not announce changes made over the API.
func (s *Service) UpdateSlideshow(ctx context.Context, minutes int32, shuffle bool) (*corev1.Status, error) {
	if minutes != 0 && !slices.Contains(slideshowIntervals, minutes) {
		return nil, errs.New(ErrInvalidArgument, "interval_minutes must be 0 or one of %v", slideshowIntervals)
	}
	if err := s.requireLeader(); err != nil {
		return nil, err
	}
	conn, err := s.artConn()
	if err != nil {
		return nil, err
	}
	req := samsung.Slideshow{Value: slideshowOff, CategoryID: slideshowCategory, Type: slideshowInOrder}
	if minutes > 0 {
		req.Value = strconv.Itoa(int(minutes))
		if shuffle {
			req.Type = slideshowShuffle
		}
	}
	if err := do(s, ctx, "set_slideshow_status", s.opts.RequestTimeout, func(ctx context.Context) error {
		return conn.SetSlideshowStatus(ctx, req)
	}); err != nil {
		return nil, err
	}
	got, err := call(s, ctx, "get_slideshow_status", s.opts.RequestTimeout, conn.SlideshowStatus)
	if err != nil {
		return nil, fmt.Errorf("read the slideshow back: %w", err)
	}
	ss := slideshowFromTV(got)
	s.update(func(st *state) { st.slideshow = ss })
	if ss.IntervalMinutes != minutes || (minutes > 0 && ss.Shuffle != shuffle) {
		return nil, fmt.Errorf("the TV acknowledged the slideshow but reads back %s", slideshowLabel(ss))
	}
	return s.Status(), nil
}

func slideshowLabel(ss *corev1.Slideshow) string {
	if ss.IntervalMinutes == 0 {
		return "off"
	}
	order := "in order"
	if ss.Shuffle {
		order = "shuffled"
	}
	return fmt.Sprintf("every %d minutes, %s", ss.IntervalMinutes, order)
}

func cloneSlideshow(ss *corev1.Slideshow) *corev1.Slideshow {
	if ss == nil {
		return nil
	}
	return proto.CloneOf(ss)
}
