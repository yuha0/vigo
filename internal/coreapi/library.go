package coreapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/encoding/protojson"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/gen/go/vigo/core/v1/corev1connect"
	"github.com/yuha0/vigo/internal/library"
)

var errNoLibrary = connect.NewError(connect.CodeUnavailable, "the art library is not available")

type libraryHandlers struct {
	lib *library.Library
}

var _ corev1connect.LibraryServiceHandler = (*libraryHandlers)(nil)

func (h *libraryHandlers) get() (*library.Library, error) {
	if h.lib == nil {
		return nil, errNoLibrary
	}
	return h.lib, nil
}

func (h *libraryHandlers) ListArtworks(ctx context.Context, req *corev1.ListArtworksRequest) (*corev1.ListArtworksResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	resp, err := lib.List(ctx, req)
	if err != nil {
		return nil, toConnect(err)
	}
	return resp, nil
}

func (h *libraryHandlers) GetArtwork(ctx context.Context, req *corev1.GetArtworkRequest) (*corev1.GetArtworkResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	a, err := lib.Get(ctx, req.Id)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.GetArtworkResponse{Artwork: a}, nil
}

func (h *libraryHandlers) ListTags(ctx context.Context, req *corev1.ListTagsRequest) (*corev1.ListTagsResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	tags, err := lib.ListTags(ctx, req.Prefix, req.SourceId)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ListTagsResponse{Tags: tags}, nil
}

func (h *libraryHandlers) UpdateTags(ctx context.Context, req *corev1.UpdateTagsRequest) (*corev1.UpdateTagsResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	a, err := lib.UpdateTags(ctx, req.ArtworkId, req.Add, req.Remove)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.UpdateTagsResponse{Artwork: a}, nil
}

func (h *libraryHandlers) DeleteArtwork(ctx context.Context, req *corev1.DeleteArtworkRequest) (*corev1.DeleteArtworkResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	a, err := lib.Delete(ctx, req.Id)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.DeleteArtworkResponse{Artwork: a}, nil
}

func (h *libraryHandlers) CropArtwork(ctx context.Context, req *corev1.CropArtworkRequest) (*corev1.CropArtworkResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	a, err := lib.Crop(ctx, req.Id, req.Rect)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.CropArtworkResponse{Artwork: a}, nil
}

func (h *libraryHandlers) ListSources(ctx context.Context, _ *corev1.ListSourcesRequest) (*corev1.ListSourcesResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	s, err := lib.ListSources(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ListSourcesResponse{Sources: s}, nil
}

func (h *libraryHandlers) SyncSource(ctx context.Context, req *corev1.SyncSourceRequest) (*corev1.SyncSourceResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	if err := lib.Sync(ctx, req.SourceId); err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SyncSourceResponse{}, nil
}

// imageHandler serves a library rendition. Source renditions are
// content-addressed, so they never change under the same URL.
func imageHandler(lib *library.Library, render func(*library.Library, context.Context, string) ([]byte, string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lib == nil {
			writeErr(w, errNoLibrary)
			return
		}
		id := r.PathValue("artwork_id")
		data, etag, err := render(lib, r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		setThumbCaching(w, id)
		serveJPEG(w, r, data, etag)
	}
}

// setThumbCaching: source renditions are content-addressed and never change
// under the same URL; TV thumbnails can be refreshed, so they revalidate.
func setThumbCaching(w http.ResponseWriter, id string) {
	if strings.HasPrefix(id, "sha256:") {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "private, no-cache")
	}
}

// storedThumbnails answers thumbnail requests from the database on any
// replica, and passes the rest (nothing stored yet) on, to the leader.
func storedThumbnails(lib *library.Library, next http.Handler) http.Handler {
	if lib == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := thumbnailID(lib, r)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		data, etag, status, err := lib.StoredThumbnail(r.Context(), id)
		switch {
		case err == nil && status == "ok":
			setThumbCaching(w, id)
			serveJPEG(w, r, data, etag)
		case err == nil && status == "missing":
			writeError(w, connect.CodeNotFound, "the TV has no thumbnail for this artwork")
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// thumbnailID maps a thumbnail request to an artwork id.
func thumbnailID(lib *library.Library, r *http.Request) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 3 || parts[2] != "thumbnail" {
		return "", false
	}
	switch parts[0] {
	case "library":
		return parts[1], true
	case "art":
		id, err := lib.ArtworkForContent(r.Context(), parts[1])
		return id, err == nil
	}
	return "", false
}

// stagingHandler stages a browser upload: multipart "file" and "sha256",
// the hex hash of the file. The file is buffered in memory, bounded by
// maxBytes, because the hash may arrive after it.
func stagingHandler(lib *library.Library, maxBytes int64, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lib == nil {
			writeErr(w, errNoLibrary)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, connect.CodeInvalidArgument, "the request must be multipart/form-data")
			return
		}
		var (
			file     []byte
			haveFile bool
			sha      string
		)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				writeUploadReadError(w, err)
				return
			}
			switch part.FormName() {
			case "file":
				file, err = io.ReadAll(part)
				haveFile = true
			case "sha256":
				var b []byte
				b, err = io.ReadAll(io.LimitReader(part, 128))
				sha = strings.TrimSpace(string(b))
			default:
				_, err = io.Copy(io.Discard, part)
			}
			part.Close()
			if err != nil {
				writeUploadReadError(w, err)
				return
			}
		}
		if !haveFile || len(file) == 0 {
			writeError(w, connect.CodeInvalidArgument, "the file field is required")
			return
		}
		if sha == "" {
			writeError(w, connect.CodeInvalidArgument, "the sha256 field is required")
			return
		}
		staged, err := lib.Stage(r.Context(), file, sha)
		if err != nil {
			log.Warn("stage upload", "err", err)
			writeErr(w, err)
			return
		}
		b, err := protojson.Marshal(staged)
		if err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if staged.Existing == nil {
			w.WriteHeader(http.StatusCreated)
		}
		w.Write(b)
	}
}

// stagedImageHandler serves the preview of a staged photo from the
// staging area, where it was made when the photo was staged.
func stagedImageHandler(lib *library.Library) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lib == nil {
			writeErr(w, errNoLibrary)
			return
		}
		id := r.PathValue("staging_id")
		f, err := lib.StagedPreview(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			writeErr(w, err)
			return
		}
		// A staging id names one upload: its preview never changes.
		w.Header().Set("ETag", `"staged-`+id[:16]+`"`)
		w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
		w.Header().Set("Content-Type", "image/jpeg")
		http.ServeContent(w, r, "", fi.ModTime(), f)
	}
}

func writeUploadReadError(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, connect.CodeResourceExhausted, fmt.Sprintf("upload is larger than %d bytes", tooBig.Limit))
		return
	}
	writeError(w, connect.CodeInvalidArgument, "the upload could not be read; it may have been interrupted")
}

func itemResults(ids []string, outcomes []error) []*corev1.ItemResult {
	out := make([]*corev1.ItemResult, len(ids))
	for i, id := range ids {
		r := &corev1.ItemResult{Id: id}
		if err := outcomes[i]; err != nil {
			code := codeOf(err)
			r.ErrorCode = code.String()
			r.ErrorMessage = userMessage(err, code)
		}
		out[i] = r
	}
	return out
}

func (h *libraryHandlers) DeleteArtworks(ctx context.Context, req *corev1.DeleteArtworksRequest) (*corev1.DeleteArtworksResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	outcomes, err := lib.DeleteMany(ctx, req.Ids)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.DeleteArtworksResponse{Results: itemResults(req.Ids, outcomes)}, nil
}

func (h *libraryHandlers) SetVigoSlideshowMembership(ctx context.Context, req *corev1.SetVigoSlideshowMembershipRequest) (*corev1.SetVigoSlideshowMembershipResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	outcomes, err := lib.SetVigoSlideshowMembership(ctx, req.Ids, req.Included)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SetVigoSlideshowMembershipResponse{Results: itemResults(req.Ids, outcomes)}, nil
}

func (h *libraryHandlers) ListVigoSlideshow(ctx context.Context, _ *corev1.ListVigoSlideshowRequest) (*corev1.ListVigoSlideshowResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	arts, err := lib.ListVigoSlideshow(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.ListVigoSlideshowResponse{Artworks: arts}, nil
}

func (h *libraryHandlers) SaveVigoSlideshow(ctx context.Context, req *corev1.SaveVigoSlideshowRequest) (*corev1.SaveVigoSlideshowResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	arts, err := lib.SaveVigoSlideshow(ctx, req.Ids, req.ExpectedIds)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SaveVigoSlideshowResponse{Artworks: arts}, nil
}

func (h *libraryHandlers) SetFavourite(ctx context.Context, req *corev1.SetFavouriteRequest) (*corev1.SetFavouriteResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	outcomes, err := lib.SetFavourite(ctx, req.Ids, req.Favourite)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SetFavouriteResponse{Results: itemResults(req.Ids, outcomes)}, nil
}

func (h *libraryHandlers) RefreshThumbnails(ctx context.Context, req *corev1.RefreshThumbnailsRequest) (*corev1.RefreshThumbnailsResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	outcomes, err := lib.RefreshThumbnails(ctx, req.Ids)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.RefreshThumbnailsResponse{Results: itemResults(req.Ids, outcomes)}, nil
}

func (h *libraryHandlers) SetArtworkTitle(ctx context.Context, req *corev1.SetArtworkTitleRequest) (*corev1.SetArtworkTitleResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	a, err := lib.SetTitle(ctx, req.Id, req.Title)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SetArtworkTitleResponse{Artwork: a}, nil
}

func (h *libraryHandlers) CheckImports(ctx context.Context, req *corev1.CheckImportsRequest) (*corev1.CheckImportsResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	existing, err := lib.CheckImports(ctx, req.Sha256)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.CheckImportsResponse{Existing: existing}, nil
}

func (h *libraryHandlers) ImportStaged(ctx context.Context, req *corev1.ImportStagedRequest) (*corev1.ImportStagedResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	results, err := lib.ImportStaged(ctx, req.Items)
	var conflict *library.StagedConflictError
	if errors.As(err, &conflict) {
		ce := connect.NewError(connect.CodeAlreadyExists, sentence(conflict.Error()))
		if d, derr := connectproto.NewErrorDetail(&corev1.ImportStagedConflict{StagingIds: conflict.StagingIDs}); derr == nil {
			ce = ce.WithDetail(d)
		}
		return nil, ce
	}
	if err != nil {
		return nil, toConnect(err)
	}
	resp := &corev1.ImportStagedResponse{}
	for i, r := range results {
		out := &corev1.ImportStagedResult{StagingId: req.Items[i].StagingId, Artwork: r.Artwork}
		if r.Err != nil {
			code := codeOf(r.Err)
			out.ErrorCode = code.String()
			out.ErrorMessage = userMessage(r.Err, code)
		}
		resp.Results = append(resp.Results, out)
	}
	return resp, nil
}

func (h *libraryHandlers) DiscardStaged(_ context.Context, req *corev1.DiscardStagedRequest) (*corev1.DiscardStagedResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	if err := lib.DiscardStaged(req.StagingIds); err != nil {
		return nil, toConnect(err)
	}
	return &corev1.DiscardStagedResponse{}, nil
}

func (h *libraryHandlers) SetWantOnTV(ctx context.Context, req *corev1.SetWantOnTVRequest) (*corev1.SetWantOnTVResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	outcomes, err := lib.SetWantOnTV(ctx, req.Ids, req.Want)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SetWantOnTVResponse{Results: itemResults(req.Ids, outcomes)}, nil
}

func (h *libraryHandlers) SyncTV(ctx context.Context, _ *corev1.SyncTVRequest) (*corev1.SyncTVResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	st, err := lib.SyncTV(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SyncTVResponse{Storage: st}, nil
}

func (h *libraryHandlers) GetTVStorage(ctx context.Context, _ *corev1.GetTVStorageRequest) (*corev1.GetTVStorageResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	st, arts, err := lib.TVStorage(ctx)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.GetTVStorageResponse{Storage: st, Artworks: arts}, nil
}

func (h *libraryHandlers) SetTVStorageLimit(ctx context.Context, req *corev1.SetTVStorageLimitRequest) (*corev1.SetTVStorageLimitResponse, error) {
	lib, err := h.get()
	if err != nil {
		return nil, err
	}
	st, err := lib.SetTVStorageLimit(ctx, req.LimitBytes)
	if err != nil {
		return nil, toConnect(err)
	}
	return &corev1.SetTVStorageLimitResponse{Storage: st}, nil
}
