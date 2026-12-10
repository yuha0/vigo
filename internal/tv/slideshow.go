package tv

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/samsung"
)

// Slideshows (docs/design.md "Slideshows"). At most one runs: the TV's own
// (native), whose only record is the TV, or vigo's, whose only record is the
// database. Starting one stops the other, and the TV starting its own, e.g.
// from its menu, stops vigo's.

const (
	myPhotosCategory   = "MY-C0002"
	favouritesCategory = "MY-C0004"
	nativeInOrder      = "slideshow"
	nativeShuffle      = "shuffleslideshow"
	nativeOff          = "off"
)

// nativeIntervals are the minutes set_slideshow_status accepts; others are
// refused with error_code -7 (docs/tv-api.md §5 "Slideshow").
var nativeIntervals = []int32{3, 15, 60, 720, 1440, 10080}

// vigoIntervals are the minutes vigo's slideshow offers.
var vigoIntervals = []int32{1, 5, 15, 30, 60, 180, 720, 1440, 10080}

// nativeFromTV converts get_slideshow_status. An interval the TV reports but
// vigo does not know is kept, so the UI shows what the TV does.
func nativeFromTV(s samsung.Slideshow) *corev1.NativeSlideshow {
	out := &corev1.NativeSlideshow{
		Source:          corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_MY_PHOTOS,
		IntervalOptions: slices.Clone(nativeIntervals),
	}
	if s.CategoryID == favouritesCategory {
		out.Source = corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_FAVOURITES
	}
	if n, err := strconv.Atoi(s.Value); err == nil && n > 0 {
		out.IntervalMinutes = int32(n)
		out.Shuffle = s.Type == nativeShuffle
	}
	return out
}

func sourceCategory(src corev1.NativeSlideshowSource) string {
	if src == corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_FAVOURITES {
		return favouritesCategory
	}
	return myPhotosCategory
}

// slideshowStatus composes Status.slideshow, or nil before anything is known.
func slideshowStatus(st *state) *corev1.Slideshow {
	if st.native == nil && !st.vigoLoaded {
		return nil
	}
	out := &corev1.Slideshow{Kind: corev1.SlideshowKind_SLIDESHOW_KIND_OFF}
	if st.native != nil {
		out.Native = cloneNative(st.native)
		if st.native.IntervalMinutes > 0 {
			out.Kind = corev1.SlideshowKind_SLIDESHOW_KIND_NATIVE
		}
	}
	if st.vigoLoaded {
		v := st.vigo
		out.Vigo = &corev1.VigoSlideshow{
			Running:         v.Running,
			IntervalMinutes: int32(v.IntervalMinutes),
			Shuffle:         v.Shuffle,
			ArtworkCount:    st.vigoCount,
			IntervalOptions: slices.Clone(vigoIntervals),
		}
		if v.Running {
			out.Kind = corev1.SlideshowKind_SLIDESHOW_KIND_VIGO
			if !v.LastChangedAt.IsZero() {
				out.Vigo.NextChangeAt = timestamppb.New(v.LastChangedAt.Add(time.Duration(v.IntervalMinutes) * time.Minute))
			}
		}
	}
	return out
}

func cloneNative(n *corev1.NativeSlideshow) *corev1.NativeSlideshow {
	return &corev1.NativeSlideshow{
		IntervalMinutes: n.IntervalMinutes,
		Shuffle:         n.Shuffle,
		Source:          n.Source,
		IntervalOptions: slices.Clone(n.IntervalOptions),
	}
}

// refreshSlideshow reads the native slideshow. If the TV runs it while
// vigo's runs too, it was started on the TV, and vigo's stops.
func (s *Service) refreshSlideshow(ctx context.Context, conn samsung.ArtConn) {
	ss, err := call(s, ctx, "get_slideshow_status", s.opts.RequestTimeout, conn.SlideshowStatus)
	if err != nil {
		return
	}
	native := nativeFromTV(ss)
	s.update(func(st *state) { st.native = native })
	if native.IntervalMinutes > 0 {
		s.slideMu.Lock()
		defer s.slideMu.Unlock()
		if err := s.stopVigoSlideshowLocked(ctx, "the TV's own slideshow started"); err != nil {
			s.log.Error("stop vigo's slideshow", "err", err)
		}
	}
}

// UpdateSlideshow starts the slideshow of the requested kind with its
// settings, stopping the other, or stops both.
func (s *Service) UpdateSlideshow(ctx context.Context, req *corev1.UpdateSlideshowRequest) (*corev1.Status, error) {
	minutes := req.GetIntervalMinutes()
	switch req.GetKind() {
	case corev1.SlideshowKind_SLIDESHOW_KIND_OFF:
	case corev1.SlideshowKind_SLIDESHOW_KIND_NATIVE:
		if !slices.Contains(nativeIntervals, minutes) {
			return nil, errs.New(ErrInvalidArgument, "interval_minutes must be one of %v for the native slideshow", nativeIntervals)
		}
	case corev1.SlideshowKind_SLIDESHOW_KIND_VIGO:
		if !slices.Contains(vigoIntervals, minutes) {
			return nil, errs.New(ErrInvalidArgument, "interval_minutes must be one of %v for vigo's slideshow", vigoIntervals)
		}
	default:
		return nil, errs.New(ErrInvalidArgument, "kind is required")
	}
	if err := s.requireLeader(); err != nil {
		return nil, err
	}
	conn, err := s.artConn()
	if err != nil {
		return nil, err
	}
	s.slideMu.Lock()
	defer s.slideMu.Unlock()

	switch req.GetKind() {
	case corev1.SlideshowKind_SLIDESHOW_KIND_OFF:
		if err := s.stopVigoSlideshowLocked(ctx, "stopped"); err != nil {
			return nil, err
		}
		if err := s.setNative(ctx, conn, 0, false, req.GetSource()); err != nil {
			return nil, err
		}
	case corev1.SlideshowKind_SLIDESHOW_KIND_NATIVE:
		if err := s.stopVigoSlideshowLocked(ctx, "the native slideshow was chosen"); err != nil {
			return nil, err
		}
		if err := s.setNative(ctx, conn, minutes, req.GetShuffle(), req.GetSource()); err != nil {
			return nil, err
		}
	case corev1.SlideshowKind_SLIDESHOW_KIND_VIGO:
		if err := s.setNative(ctx, conn, 0, false, req.GetSource()); err != nil {
			return nil, err
		}
		v := s.vigoSlideshow()
		if !v.Running {
			// The first artwork is due at once.
			v.LastChangedAt = time.Time{}
		}
		v.Running, v.IntervalMinutes, v.Shuffle = true, int(minutes), req.GetShuffle()
		if err := s.saveVigoSlideshowLocked(ctx, v); err != nil {
			return nil, err
		}
		s.log.Info("vigo's slideshow started", "interval_minutes", minutes, "shuffle", v.Shuffle)
		s.signal(s.slideKick)
	}
	return s.Status(), nil
}

// setNative sets the native slideshow, 0 minutes for off, and reads it back:
// the TV does not announce changes made over the API. Turning off a
// slideshow already known to be off sends nothing.
func (s *Service) setNative(ctx context.Context, conn samsung.ArtConn, minutes int32, shuffle bool, src corev1.NativeSlideshowSource) error {
	if minutes == 0 {
		s.mu.Lock()
		off := s.st.native != nil && s.st.native.IntervalMinutes == 0
		s.mu.Unlock()
		if off {
			return nil
		}
	}
	req := samsung.Slideshow{Value: nativeOff, CategoryID: sourceCategory(src), Type: nativeInOrder}
	if minutes > 0 {
		req.Value = strconv.Itoa(int(minutes))
		if shuffle {
			req.Type = nativeShuffle
		}
	}
	if err := do(s, ctx, "set_slideshow_status", s.opts.RequestTimeout, func(ctx context.Context) error {
		return conn.SetSlideshowStatus(ctx, req)
	}); err != nil {
		return err
	}
	got, err := call(s, ctx, "get_slideshow_status", s.opts.RequestTimeout, conn.SlideshowStatus)
	if err != nil {
		return fmt.Errorf("read the slideshow back: %w", err)
	}
	native := nativeFromTV(got)
	s.update(func(st *state) { st.native = native })
	wantSrc := src
	if wantSrc == corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_UNSPECIFIED {
		wantSrc = corev1.NativeSlideshowSource_NATIVE_SLIDESHOW_SOURCE_MY_PHOTOS
	}
	if native.IntervalMinutes != minutes || (minutes > 0 && (native.Shuffle != shuffle || native.Source != wantSrc)) {
		return fmt.Errorf("the TV acknowledged the slideshow but reads back %s", nativeLabel(native))
	}
	return nil
}

func nativeLabel(n *corev1.NativeSlideshow) string {
	if n.IntervalMinutes == 0 {
		return "off"
	}
	order := "in order"
	if n.Shuffle {
		order = "shuffled"
	}
	return fmt.Sprintf("every %d minutes, %s, from %s", n.IntervalMinutes, order, sourceCategory(n.Source))
}
