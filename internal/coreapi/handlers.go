package coreapi

import (
	"context"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/gen/go/vigo/core/v1/corev1connect"
	"github.com/yuha0/vigo/internal/samsung"
	"github.com/yuha0/vigo/internal/tv"
)

type handlers struct {
	tv *tv.Service
}

var (
	_ corev1connect.TVServiceHandler      = (*handlers)(nil)
	_ corev1connect.ArtServiceHandler     = (*handlers)(nil)
	_ corev1connect.PairingServiceHandler = (*handlers)(nil)
	_ corev1connect.ConfigServiceHandler  = (*handlers)(nil)
)

func (h *handlers) GetStatus(ctx context.Context, _ *corev1.GetStatusRequest) (*corev1.GetStatusResponse, error) {
	return &corev1.GetStatusResponse{Status: h.tv.Status()}, nil
}

func (h *handlers) Refresh(ctx context.Context, _ *corev1.RefreshRequest) (*corev1.RefreshResponse, error) {
	st, err := h.tv.Refresh(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.RefreshResponse{Status: st}, nil
}

// watchHeartbeat is how long a WatchEvents stream may stay silent before the
// current Status is sent again. Proxies close streams that carry no data for a
// while (Envoy's default stream idle timeout is 5 minutes).
var watchHeartbeat = time.Minute

func (h *handlers) WatchEvents(ctx context.Context, _ *corev1.WatchEventsRequest, stream corev1connect.TVServiceWatchEventsServerStream) error {
	first, events, cancel := h.tv.Subscribe()
	defer cancel()
	err := stream.Send(&corev1.WatchEventsResponse{
		Time:  timestamppb.Now(),
		Event: &corev1.WatchEventsResponse_Status{Status: first},
	})
	if err != nil {
		return err
	}
	beat := time.NewTicker(watchHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			if err := stream.Send(ev); err != nil {
				return err
			}
			beat.Reset(watchHeartbeat)
		case <-beat.C:
			err := stream.Send(&corev1.WatchEventsResponse{
				Time:  timestamppb.Now(),
				Event: &corev1.WatchEventsResponse_Status{Status: h.tv.Status()},
			})
			if err != nil {
				return err
			}
		}
	}
}

func (h *handlers) ShowArt(ctx context.Context, req *corev1.ShowArtRequest) (*corev1.ShowArtResponse, error) {
	st, err := h.tv.ShowArt(ctx, req.ContentId)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ShowArtResponse{Status: st}, nil
}

func (h *handlers) SetArtMode(ctx context.Context, req *corev1.SetArtModeRequest) (*corev1.SetArtModeResponse, error) {
	st, err := h.tv.SetArtMode(ctx, req.On)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SetArtModeResponse{Status: st}, nil
}

func (h *handlers) ListSettings(ctx context.Context, _ *corev1.ListSettingsRequest) (*corev1.ListSettingsResponse, error) {
	settings, err := h.tv.ListSettings(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ListSettingsResponse{Settings: settings}, nil
}

func (h *handlers) UpdateSetting(ctx context.Context, req *corev1.UpdateSettingRequest) (*corev1.UpdateSettingResponse, error) {
	setting, confirmed, err := h.tv.UpdateSetting(ctx, req)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.UpdateSettingResponse{Setting: setting, Confirmed: confirmed}, nil
}

func (h *handlers) SendKey(ctx context.Context, req *corev1.SendKeyRequest) (*corev1.SendKeyResponse, error) {
	var action samsung.KeyAction
	switch req.Action {
	case corev1.KeyAction_KEY_ACTION_UNSPECIFIED, corev1.KeyAction_KEY_ACTION_CLICK:
		action = samsung.KeyClick
	case corev1.KeyAction_KEY_ACTION_PRESS:
		action = samsung.KeyPress
	case corev1.KeyAction_KEY_ACTION_RELEASE:
		action = samsung.KeyRelease
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, "unknown key action")
	}
	if err := h.tv.SendKey(ctx, req.Key, action); err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SendKeyResponse{}, nil
}

func (h *handlers) UpdateSlideshow(ctx context.Context, req *corev1.UpdateSlideshowRequest) (*corev1.UpdateSlideshowResponse, error) {
	st, err := h.tv.UpdateSlideshow(ctx, req)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.UpdateSlideshowResponse{Status: st}, nil
}

func (h *handlers) ListArt(ctx context.Context, req *corev1.ListArtRequest) (*corev1.ListArtResponse, error) {
	arts, cats, err := h.tv.ListArt(ctx, req.CategoryId)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ListArtResponse{Artworks: arts, CategoryIds: cats}, nil
}

func (h *handlers) SelectArt(ctx context.Context, req *corev1.SelectArtRequest) (*corev1.SelectArtResponse, error) {
	st, err := h.tv.SelectArt(ctx, req.ContentId)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SelectArtResponse{Status: st}, nil
}

func (h *handlers) DeleteArt(ctx context.Context, req *corev1.DeleteArtRequest) (*corev1.DeleteArtResponse, error) {
	deleted, err := h.tv.DeleteArt(ctx, req.ContentIds)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.DeleteArtResponse{DeletedContentIds: deleted}, nil
}

func (h *handlers) ListMattes(ctx context.Context, _ *corev1.ListMattesRequest) (*corev1.ListMattesResponse, error) {
	types, colors, err := h.tv.ListMattes(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ListMattesResponse{MatteTypes: types, Colors: colors}, nil
}

func (h *handlers) ChangeMatte(ctx context.Context, req *corev1.ChangeMatteRequest) (*corev1.ChangeMatteResponse, error) {
	art, err := h.tv.ChangeMatte(ctx, req.ContentId, req.MatteId, req.PortraitMatteId)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ChangeMatteResponse{Artwork: art}, nil
}

func (h *handlers) GetPairing(ctx context.Context, _ *corev1.GetPairingRequest) (*corev1.GetPairingResponse, error) {
	return &corev1.GetPairingResponse{Pairing: h.tv.Pairing()}, nil
}

func (h *handlers) StartPairing(ctx context.Context, _ *corev1.StartPairingRequest) (*corev1.StartPairingResponse, error) {
	p, err := h.tv.StartPairing(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.StartPairingResponse{Pairing: p}, nil
}

func (h *handlers) CancelPairing(ctx context.Context, _ *corev1.CancelPairingRequest) (*corev1.CancelPairingResponse, error) {
	return &corev1.CancelPairingResponse{Pairing: h.tv.CancelPairing()}, nil
}

func configToProto(c tv.Config) *corev1.Config {
	return &corev1.Config{TvHost: c.Host, TvPort: int32(c.Port), ClientName: c.ClientName}
}

func (h *handlers) GetConfig(ctx context.Context, _ *corev1.GetConfigRequest) (*corev1.GetConfigResponse, error) {
	return &corev1.GetConfigResponse{Config: configToProto(h.tv.Config())}, nil
}

func (h *handlers) UpdateConfig(ctx context.Context, req *corev1.UpdateConfigRequest) (*corev1.UpdateConfigResponse, error) {
	c := req.Config
	if c == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "config is required")
	}
	cfg, err := h.tv.UpdateConfig(ctx, tv.Config{Host: c.TvHost, Port: int(c.TvPort), ClientName: c.ClientName})
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.UpdateConfigResponse{Config: configToProto(cfg)}, nil
}
