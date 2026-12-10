package coreapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/encoding/protojson"

	corev1 "github.com/yuha0/vigo/gen/go/vigo/core/v1"
	"github.com/yuha0/vigo/gen/go/vigo/core/v1/corev1connect"
	homev1 "github.com/yuha0/vigo/gen/go/vigo/home/v1"
	"github.com/yuha0/vigo/gen/go/vigo/home/v1/homev1connect"
	"github.com/yuha0/vigo/internal/db/dbtest"
	"github.com/yuha0/vigo/internal/imageprep"
	"github.com/yuha0/vigo/internal/library"
	"github.com/yuha0/vigo/internal/metrics"
	"github.com/yuha0/vigo/internal/pki"
	"github.com/yuha0/vigo/internal/pki/pkitest"
	"github.com/yuha0/vigo/internal/samsung/fake"
	"github.com/yuha0/vigo/internal/source"
	_ "github.com/yuha0/vigo/internal/source/file"
	"github.com/yuha0/vigo/internal/tv"
)

type env struct {
	url    string
	opsURL string
	tv     *fake.TV
	svc    *tv.Service
	server *Server
}

type envOpts struct {
	standby bool
	web     fstest.MapFS
	tweak   func(*Options)
}

func newService(t *testing.T, replica string, run bool) (*tv.Service, *fake.TV, *metrics.Metrics) {
	t.Helper()
	ctx := context.Background()
	st := tv.NewMemoryStore()
	if err := st.SetToken(ctx, fake.Token, "vigo"); err != nil {
		t.Fatal(err)
	}
	ftv := fake.New()
	m := metrics.New()
	svc, err := tv.New(tv.Options{
		Defaults:         tv.Config{Host: "tv.test", Port: 8002, ClientName: "vigo"},
		Store:            st,
		NewClient:        ftv.Client,
		Metrics:          m,
		Replica:          replica,
		PollInterval:     20 * time.Millisecond,
		WakeTimeout:      500 * time.Millisecond,
		WakePollInterval: 5 * time.Millisecond,
		ReconnectMin:     5 * time.Millisecond,
		ReconnectMax:     20 * time.Millisecond,
		// The upload pipeline at a small size: these tests are about the API.
		Prepare: func(r io.Reader, fit imageprep.Fit) ([]byte, error) { return imageprep.PrepareTo(r, fit, 64, 36) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if run {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { svc.Run(runCtx); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	t.Cleanup(svc.Close)
	return svc, ftv, m
}

func serveH2C(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config = NewServer("", h)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

func newEnv(t *testing.T, o envOpts) *env {
	t.Helper()
	svc, ftv, m := newService(t, "core-0", !o.standby)
	opts := Options{TV: svc, Metrics: m}
	if o.web != nil {
		opts.Web = o.web
	}
	if o.tweak != nil {
		o.tweak(&opts)
	}
	server, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{url: serveH2C(t, server.Public()), opsURL: serveH2C(t, server.Ops()), tv: ftv, svc: svc, server: server}
	if !o.standby {
		e.waitConnected(t)
	}
	return e
}

func (e *env) waitConnected(t *testing.T) {
	t.Helper()
	waitConnected(t, e.svc)
}

func waitConnected(t *testing.T, svc *tv.Service) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := svc.Status()
		if st.Connection == corev1.ConnectionState_CONNECTION_STATE_CONNECTED && st.Power == corev1.PowerState_POWER_STATE_ON {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("never connected")
}

func h2cClient() *http.Client {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &http.Client{Transport: &http.Transport{Protocols: &p}}
}

func connectCode(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return connect.CodeUnknown
}

func TestUnaryRPCs(t *testing.T) {
	e := newEnv(t, envOpts{})
	ctx := context.Background()
	tvc := corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
	art := corev1connect.NewArtServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
	pairing := corev1connect.NewPairingServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
	config := corev1connect.NewConfigServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))

	st, err := tvc.GetStatus(ctx, &corev1.GetStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if s := st.Status; !s.ShowingArt || !s.Leader || s.Replica != "core-0" || s.Device.GetModel() != "24_PTM_FTV_T09" {
		t.Errorf("status = %v", s)
	}

	tests := []struct {
		name string
		call func() error
		want connect.Code
	}{
		{"send KEY_POWER", func() error {
			_, err := tvc.SendKey(ctx, &corev1.SendKeyRequest{Key: "KEY_POWER"})
			return err
		}, connect.CodeInvalidArgument},
		{"send KEY_UP", func() error {
			_, err := tvc.SendKey(ctx, &corev1.SendKeyRequest{Key: "KEY_UP", Action: corev1.KeyAction_KEY_ACTION_CLICK})
			return err
		}, 0},
		{"delete samsung art", func() error {
			_, err := art.DeleteArt(ctx, &corev1.DeleteArtRequest{ContentIds: []string{"SAM-S2701"}})
			return err
		}, connect.CodeInvalidArgument},
		{"delete unknown", func() error {
			_, err := art.DeleteArt(ctx, &corev1.DeleteArtRequest{ContentIds: []string{"MY_F0999"}})
			return err
		}, connect.CodeNotFound},
		{"unknown setting", func() error {
			_, err := tvc.UpdateSetting(ctx, &corev1.UpdateSettingRequest{Key: "volume", Value: &corev1.UpdateSettingRequest_IntValue{IntValue: 3}})
			return err
		}, connect.CodeNotFound},
		{"select empty", func() error {
			_, err := art.SelectArt(ctx, &corev1.SelectArtRequest{})
			return err
		}, connect.CodeInvalidArgument},
		{"update config without config", func() error {
			_, err := config.UpdateConfig(ctx, &corev1.UpdateConfigRequest{})
			return err
		}, connect.CodeInvalidArgument},
	}
	for _, tt := range tests {
		err := tt.call()
		if tt.want == 0 {
			if err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
			continue
		}
		if got := connectCode(err); got != tt.want {
			t.Errorf("%s: code = %v (%v), want %v", tt.name, got, err, tt.want)
		}
	}

	upd, err := tvc.UpdateSetting(ctx, &corev1.UpdateSettingRequest{Key: "motion_timer", Value: &corev1.UpdateSettingRequest_EnumValue{EnumValue: "off"}})
	if err != nil {
		t.Fatal(err)
	}
	if !upd.Confirmed || upd.Setting.GetEnum().GetValue() != "off" {
		t.Errorf("update = %v", upd)
	}

	list, err := art.ListArt(ctx, &corev1.ListArtRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Artworks) != 10 || len(list.CategoryIds) != 3 {
		t.Errorf("list = %d artworks, categories %v", len(list.Artworks), list.CategoryIds)
	}

	p, err := pairing.GetPairing(ctx, &corev1.GetPairingRequest{})
	if err != nil || p.Pairing.State != corev1.PairingState_PAIRING_STATE_PAIRED {
		t.Errorf("pairing = %v, %v", p, err)
	}

	cfg, err := config.GetConfig(ctx, &corev1.GetConfigRequest{})
	if err != nil || cfg.Config.TvHost != "tv.test" || cfg.Config.TvPort != 8002 {
		t.Errorf("config = %v, %v", cfg, err)
	}

	e.tv.SetReachable(false)
	_, err = tvc.ShowArt(ctx, &corev1.ShowArtRequest{})
	if got := connectCode(err); got != connect.CodeFailedPrecondition {
		t.Errorf("ShowArt unreachable: code = %v (%v)", got, err)
	}
}

func TestStandbyReplicaIsUnavailable(t *testing.T) {
	e := newEnv(t, envOpts{standby: true})
	tvc := corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
	_, err := tvc.ShowArt(context.Background(), &corev1.ShowArtRequest{})
	if got := connectCode(err); got != connect.CodeUnavailable {
		t.Errorf("code = %v", got)
	}
	st, err := tvc.GetStatus(context.Background(), &corev1.GetStatusRequest{})
	if err != nil || st.Status.Connection != corev1.ConnectionState_CONNECTION_STATE_STANDBY_REPLICA {
		t.Errorf("status = %v, %v", st, err)
	}
}

func TestWatchEventsHeartbeat(t *testing.T) {
	defer func(d time.Duration) { watchHeartbeat = d }(watchHeartbeat)
	watchHeartbeat = 50 * time.Millisecond
	e := newEnv(t, envOpts{})
	client := corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.WatchEvents(ctx, &corev1.WatchEventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for i := range 3 {
		msg, err := stream.Receive()
		if err != nil {
			t.Fatalf("message %d: stream ended: %v", i, err)
		}
		if msg.GetStatus() == nil {
			t.Fatalf("message %d = %v, want a Status", i, msg)
		}
	}
}

func TestWatchEvents(t *testing.T) {
	e := newEnv(t, envOpts{})
	clients := map[string]corev1connect.TVServiceClient{
		"connect over HTTP/1.1": corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url))),
		"gRPC over h2c":         corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(h2cClient(), e.url, connecthttp.WithGRPC()))),
	}
	for name, client := range clients {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			stream, err := client.WatchEvents(ctx, &corev1.WatchEventsRequest{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			msg, err := stream.Receive()
			if err != nil {
				t.Fatalf("no first message: %v", err)
			}
			first := msg.GetStatus()
			if first == nil || first.Connection != corev1.ConnectionState_CONNECTION_STATE_CONNECTED {
				t.Fatalf("first message = %v", msg)
			}

			want := first.ArtMode != corev1.ArtModeState_ART_MODE_STATE_ON
			go client.SetArtMode(ctx, &corev1.SetArtModeRequest{On: want})
			wantState := corev1.ArtModeState_ART_MODE_STATE_OFF
			if want {
				wantState = corev1.ArtModeState_ART_MODE_STATE_ON
			}
			var streamErr error
			for {
				msg, err := stream.Receive()
				if err != nil {
					streamErr = err
					break
				}
				if s := msg.GetStatus(); s != nil && s.ArtMode == wantState {
					return
				}
			}
			if errors.Is(streamErr, io.EOF) {
				streamErr = nil
			}
			t.Fatalf("stream ended before the art mode change: %v", streamErr)
		})
	}
}

func TestUnaryOverH2C(t *testing.T) {
	e := newEnv(t, envOpts{})
	resp, err := h2cClient().Get(e.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Errorf("protocol = %s, want HTTP/2", resp.Proto)
	}
	client := corev1connect.NewArtServiceClient(connect.NewClient(connecthttp.NewTransport(h2cClient(), e.url, connecthttp.WithGRPC())))
	if _, err := client.ListMattes(context.Background(), &corev1.ListMattesRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestThumbnail(t *testing.T) {
	e := newEnv(t, envOpts{})
	resp, err := http.Get(e.url + "/art/SAM-S2702/thumbnail")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("status %d, type %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if _, err := jpeg.Decode(bytes.NewReader(body)); err != nil {
		t.Errorf("not a JPEG: %v", err)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}

	req, _ := http.NewRequest("GET", e.url+"/art/SAM-S2702/thumbnail", nil)
	req.Header.Set("If-None-Match", etag)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("conditional status = %d", resp.StatusCode)
	}

	resp, err = http.Get(e.url + "/art/NOPE/thumbnail")
	if err != nil {
		t.Fatal(err)
	}
	var errBody struct{ Code, Message string }
	json.NewDecoder(resp.Body).Decode(&errBody)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || errBody.Code != "failed_precondition" {
		t.Errorf("unknown thumbnail: %d %+v", resp.StatusCode, errBody)
	}
}

func multipartBody(t *testing.T, fields map[string]string, file []byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if file != nil {
		fw, _ := mw.CreateFormFile("file", "photo.jpg")
		fw.Write(file)
	}
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	mw.Close()
	return mw.FormDataContentType(), &buf
}

func TestLibraryWithoutDatabase(t *testing.T) {
	e := newEnv(t, envOpts{})
	_, err := corev1connect.NewLibraryServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url))).ListArtworks(context.Background(), &corev1.ListArtworksRequest{})
	if connectCode(err) != connect.CodeUnavailable {
		t.Errorf("ListArtworks: %v", err)
	}
	ctype, body := multipartBody(t, nil, []byte("x"))
	resp, err := http.Post(e.url+"/library/staging", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("upload without a library: %d", resp.StatusCode)
	}
	resp, err = http.Post(e.url+"/art", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /art still served: %d", resp.StatusCode)
	}
}

func multipartFile(t *testing.T, name string, data []byte, fields map[string]string) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if data != nil {
		fw, _ := mw.CreateFormFile("file", name)
		fw.Write(data)
	}
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	mw.Close()
	return mw.FormDataContentType(), &buf
}

func TestLibraryHTTP(t *testing.T) {
	dbe := dbtest.Open(t)
	svc, _, m := newService(t, "core-0", true)
	waitConnected(t, svc)
	root := t.TempDir()
	reg, err := source.NewRegistry([]string{"file://" + root + "?id=art"})
	if err != nil {
		t.Fatal(err)
	}
	lib, err := library.New(library.Options{DB: dbe.DB, TV: svc, Sources: reg, CacheDir: t.TempDir(), StagingDir: t.TempDir(), Metrics: m, SyncInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLibraryHook(lib)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { lib.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for lib.Sync(ctx, "art") != nil {
		time.Sleep(10 * time.Millisecond)
	}
	e := newEnv(t, envOpts{standby: true, tweak: func(o *Options) {
		o.Library = lib
		o.MaxUploadBytes = 1 << 20
	}})

	var img bytes.Buffer
	jpeg.Encode(&img, image.NewRGBA(image.Rect(0, 0, 400, 300)), nil)
	var other bytes.Buffer
	jpeg.Encode(&other, image.NewGray(image.Rect(0, 0, 300, 400)), nil)
	sha := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

	tests := []struct {
		name     string
		file     string
		data     []byte
		fields   map[string]string
		wantCode int
		wantErr  string
	}{
		{name: "staged", file: "IMG_0001.jpg", data: img.Bytes(), fields: map[string]string{"sha256": sha(img.Bytes())}, wantCode: 201},
		{name: "another", file: "portrait.jpg", data: other.Bytes(), fields: map[string]string{"sha256": sha(other.Bytes())}, wantCode: 201},
		{name: "wrong hash", file: "x.jpg", data: img.Bytes(), fields: map[string]string{"sha256": sha(other.Bytes())}, wantCode: 400, wantErr: "invalid_argument"},
		{name: "no hash", file: "x.jpg", data: img.Bytes(), wantCode: 400, wantErr: "invalid_argument"},
		{name: "not an image", file: "x.heic", data: []byte("ftypheic"), fields: map[string]string{"sha256": sha([]byte("ftypheic"))}, wantCode: 400, wantErr: "invalid_argument"},
		{name: "no file", fields: map[string]string{"sha256": sha(img.Bytes())}, wantCode: 400, wantErr: "invalid_argument"},
		{name: "too large", file: "big.jpg", data: bytes.Repeat([]byte{1}, 2<<20), wantCode: 429, wantErr: "resource_exhausted"},
	}
	var staged []*corev1.StagedPhoto
	for _, tt := range tests {
		ctype, body := multipartFile(t, tt.file, tt.data, tt.fields)
		resp, err := http.Post(e.url+"/library/staging", ctype, body)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tt.wantCode {
			t.Errorf("%s: status %d: %s", tt.name, resp.StatusCode, b)
			continue
		}
		if tt.wantErr != "" {
			var eb struct{ Code, Message string }
			if json.Unmarshal(b, &eb); eb.Code != tt.wantErr || eb.Message == "" {
				t.Errorf("%s: body %s", tt.name, b)
			}
			for _, prefix := range []string{"invalid argument", "not found:", "library:", "already exists:"} {
				if strings.Contains(strings.ToLower(eb.Message), prefix) {
					t.Errorf("%s: message has a Go prefix: %q", tt.name, eb.Message)
				}
			}
			continue
		}
		var p corev1.StagedPhoto
		if err := protojson.Unmarshal(b, &p); err != nil {
			t.Fatalf("%s: %s: %v", tt.name, b, err)
		}
		staged = append(staged, &p)
	}
	if len(staged) != 2 || staged[0].StagingId == "" || staged[0].Width != 400 {
		t.Fatalf("staged = %v", staged)
	}
	if r, err := http.Get(e.url + "/library/staging/" + staged[0].StagingId + "/image"); err != nil || r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("staged preview: %v %v", r, err)
	}

	c := corev1connect.NewLibraryServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
	// A title repeated in the request: nothing is imported, and the detail
	// names the photos to retitle.
	_, err = c.ImportStaged(ctx, &corev1.ImportStagedRequest{Items: []*corev1.ImportStagedItem{
		{StagingId: staged[0].StagingId, Title: "Lake"},
		{StagingId: staged[1].StagingId, Title: "lake"},
	}})
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeAlreadyExists || len(ce.Details()) != 1 {
		t.Fatalf("duplicate titles: %v", err)
	}
	detail, err := connectproto.UnmarshalErrorDetail(ce.Details()[0])
	if conflict, ok := detail.(*corev1.ImportStagedConflict); err != nil || !ok || len(conflict.StagingIds) != 1 {
		t.Errorf("conflict detail = %v, %v", detail, err)
	}
	imported, err := c.ImportStaged(ctx, &corev1.ImportStagedRequest{Items: []*corev1.ImportStagedItem{
		{StagingId: staged[0].StagingId, Title: "Lake"},
		{StagingId: staged[1].StagingId},
		{StagingId: "0123456789abcdef0123456789abcdef"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := imported.Results
	if len(r) != 3 || r[0].Artwork.GetTitle() != "Lake" || r[1].ErrorCode != "" || r[2].ErrorCode != "not_found" || r[2].ErrorMessage == "" {
		t.Fatalf("import results = %v", r)
	}
	uploaded := r[0].Artwork

	// Uploading it again finds it in vigo.
	ctype, body := multipartFile(t, "again.jpg", img.Bytes(), map[string]string{"sha256": sha(img.Bytes())})
	resp, err := http.Post(e.url+"/library/staging", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var again corev1.StagedPhoto
	if protojson.Unmarshal(b, &again); resp.StatusCode != 200 || again.StagingId != "" || again.Existing.GetId() != uploaded.Id {
		t.Errorf("duplicate upload: %d %s", resp.StatusCode, b)
	}
	check, err := c.CheckImports(ctx, &corev1.CheckImportsRequest{Sha256: []string{sha(img.Bytes()), sha([]byte("x"))}})
	if err != nil || len(check.Existing) != 1 {
		t.Errorf("CheckImports = %v, %v", check, err)
	}

	get := func(path string, header ...string) *http.Response {
		req, _ := http.NewRequest("GET", e.url+path, nil)
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	thumb := get("/library/" + uploaded.Id + "/thumbnail")
	if thumb.StatusCode != 200 || thumb.Header.Get("Content-Type") != "image/jpeg" || !strings.Contains(thumb.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("thumbnail: %d %v", thumb.StatusCode, thumb.Header)
	}
	if r := get("/library/"+uploaded.Id+"/thumbnail", "If-None-Match", thumb.Header.Get("ETag")); r.StatusCode != 304 {
		t.Errorf("conditional thumbnail: %d", r.StatusCode)
	}
	for path, want := range map[string]int{
		"/library/" + uploaded.Id + "/image": 200,
		"/library/tv:SAM-S2701/thumbnail":    200,
		"/library/tv:SAM-S2701/image":        404,
		"/library/sha256:nope/thumbnail":     404,
	} {
		if r := get(path); r.StatusCode != want {
			t.Errorf("GET %s: %d, want %d", path, r.StatusCode, want)
		}
	}

	list, err := c.ListArtworks(ctx, &corev1.ListArtworksRequest{SourceId: "upload"})
	if err != nil || list.Total != 2 {
		t.Errorf("list = %v, %v", list, err)
	}
	srcs, err := c.ListSources(ctx, &corev1.ListSourcesRequest{})
	var ids []string
	for _, s := range srcs.GetSources() {
		ids = append(ids, s.Id)
	}
	if err != nil || !slices.Equal(ids, []string{"upload", "art", "art-store", "tv"}) {
		t.Errorf("sources = %v, %v", srcs, err)
	}
	if _, err := c.SetArtworkTitle(ctx, &corev1.SetArtworkTitleRequest{Id: r[1].Artwork.Id, Title: "LAKE"}); connectCode(err) != connect.CodeAlreadyExists {
		t.Errorf("title in use: %v", err)
	}
	want, err := c.SetWantOnTV(ctx, &corev1.SetWantOnTVRequest{Ids: []string{uploaded.Id, "tv:SAM-S2701"}, Want: true})
	if err != nil || len(want.Results) != 2 || want.Results[0].ErrorCode != "" || want.Results[1].ErrorCode != "failed_precondition" {
		t.Errorf("SetWantOnTV = %v, %v", want, err)
	}
	storage, err := c.GetTVStorage(ctx, &corev1.GetTVStorageRequest{})
	if err != nil || storage.Storage.LimitBytes != library.DefaultTVStorageLimit || storage.Storage.PlannedBytes == 0 || len(storage.Artworks) != 1 {
		t.Errorf("GetTVStorage = %v, %v", storage, err)
	}
	if _, err := c.SetTVStorageLimit(ctx, &corev1.SetTVStorageLimitRequest{LimitBytes: 10}); connectCode(err) != connect.CodeInvalidArgument {
		t.Errorf("tiny limit: %v", err)
	}
	if _, err := c.SyncTV(ctx, &corev1.SyncTVRequest{}); err != nil {
		t.Errorf("SyncTV: %v", err)
	}
	batch, err := c.DeleteArtworks(ctx, &corev1.DeleteArtworksRequest{Ids: []string{"tv:SAM-S2701", "sha256:nope"}})
	if err != nil {
		t.Fatal(err)
	}
	if r := batch.Results; len(r) != 2 || r[0].ErrorCode != "invalid_argument" || r[1].ErrorCode != "not_found" || r[1].ErrorMessage == "" {
		t.Errorf("DeleteArtworks results = %v", r)
	}
	refresh, err := c.RefreshThumbnails(ctx, &corev1.RefreshThumbnailsRequest{Ids: []string{uploaded.Id, "tv:SAM-S2702"}})
	if err != nil {
		t.Fatal(err)
	}
	if r := refresh.Results; len(r) != 2 || r[0].ErrorCode != "invalid_argument" || r[1].ErrorCode != "" {
		t.Errorf("RefreshThumbnails results = %v", r)
	}
	if _, err := c.DeleteArtworks(ctx, &corev1.DeleteArtworksRequest{}); connectCode(err) != connect.CodeInvalidArgument {
		t.Errorf("empty batch: %v", err)
	}

	// A standby with no reachable leader still serves stored thumbnails
	// from the database, and forwards the rest.
	standbySvc, _, _ := newService(t, "core-standby", false)
	standby, err := New(Options{
		TV:      standbySvc,
		Library: lib,
		Leader:  func(context.Context) (string, error) { return "", errors.New("no leader") },
		PeerTLS: &tls.Config{},
	})
	if err != nil {
		t.Fatal(err)
	}
	standbyURL := serveH2C(t, standby.Public())
	for path, want := range map[string]int{
		"/library/tv:SAM-S2701/thumbnail":  200,
		"/art/SAM-S2701/thumbnail":         200,
		"/library/tv:NOT-STORED/thumbnail": 503,
	} {
		resp, err := http.Get(standbyURL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("standby GET %s: %d, want %d", path, resp.StatusCode, want)
		}
	}

	type codeCase struct {
		name string
		err  error
		want connect.Code
	}
	var codes []codeCase
	_, err = c.UpdateTags(ctx, &corev1.UpdateTagsRequest{ArtworkId: uploaded.Id, Remove: []string{"status/on-tv"}})
	codes = append(codes, codeCase{"remove a system tag", err, connect.CodeInvalidArgument})
	_, err = c.DeleteArtwork(ctx, &corev1.DeleteArtworkRequest{Id: "tv:SAM-S2701"})
	codes = append(codes, codeCase{"delete Art Store content", err, connect.CodeInvalidArgument})
	_, err = c.CropArtwork(ctx, &corev1.CropArtworkRequest{Id: "tv:SAM-S2701", Rect: &corev1.Rect{Width: 1, Height: 1}})
	codes = append(codes, codeCase{"crop TV-only", err, connect.CodeFailedPrecondition})
	_, err = c.GetArtwork(ctx, &corev1.GetArtworkRequest{Id: "sha256:nope"})
	codes = append(codes, codeCase{"unknown artwork", err, connect.CodeNotFound})
	_, err = c.SyncSource(ctx, &corev1.SyncSourceRequest{SourceId: "nas"})
	codes = append(codes, codeCase{"unknown source", err, connect.CodeNotFound})
	for _, cc := range codes {
		if got := connectCode(cc.err); got != cc.want {
			t.Errorf("%s: %v (%v), want %v", cc.name, got, cc.err, cc.want)
		}
	}
}

type homeStub struct {
	homev1connect.UnimplementedHomeServiceHandler
}

func (homeStub) GetProvider(context.Context, *homev1.GetProviderRequest) (*homev1.GetProviderResponse, error) {
	return &homev1.GetProviderResponse{Provider: &homev1.Provider{Protocol: homev1.Protocol_PROTOCOL_HOMEKIT, Implemented: true}}, nil
}

// serveHome serves the HomeService over mTLS with HTTP/1.1 only, as
// vigo-home does, and returns its URL.
func serveHome(t *testing.T, src *pki.Source) string {
	t.Helper()
	mux := http.NewServeMux()
	server := connect.NewServer()
	homev1connect.RegisterHomeServiceHandler(server, homeStub{})
	connecthttp.Mount(mux, server)
	srv := httptest.NewUnstartedServer(pki.Authenticate(mux))
	cfg := src.ServerTLS(func(id string) bool { return id == pki.Core })
	cfg.NextProtos = []string{"http/1.1"}
	srv.Listener = tls.NewListener(srv.Listener, cfg)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)
	return "https://" + srv.Listener.Addr().String()
}

func TestHomeProxy(t *testing.T) {
	homekit := pki.IntegrationIdentity("homekit")
	src := pkitest.Sources(t, pki.Core, homekit, pki.IntegrationIdentity("matter"))
	home := serveHome(t, src[homekit])
	impostor := serveHome(t, src[pki.IntegrationIdentity("matter")])

	down := httptest.NewServer(http.NotFoundHandler())
	downURL := "https://" + down.Listener.Addr().String()
	down.Close()

	endpoint := func(ep string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return ep, err }
	}
	tests := []struct {
		name     string
		endpoint func(context.Context) (string, error)
		want     connect.Code
	}{
		{name: "proxied", endpoint: endpoint(home, nil)},
		{name: "not configured", want: connect.CodeUnavailable},
		{name: "nothing registered", endpoint: endpoint("", errors.New("none")), want: connect.CodeUnavailable},
		{name: "down", endpoint: endpoint(downURL, nil), want: connect.CodeUnavailable},
		{name: "endpoint with another identity", endpoint: endpoint(impostor, nil), want: connect.CodeUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, envOpts{standby: true, tweak: func(o *Options) {
				if tt.endpoint != nil {
					o.HomeEndpoint = tt.endpoint
					o.HomeTLS = src[pki.Core].ClientTLS(homekit)
				}
			}})
			client := homev1connect.NewHomeServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url)))
			resp, err := client.GetProvider(context.Background(), &homev1.GetProviderRequest{})
			if tt.want != 0 {
				if got := connectCode(err); got != tt.want {
					t.Errorf("code = %v (%v), want %v", got, err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !resp.Provider.Implemented {
				t.Errorf("provider = %v", resp.Provider)
			}
		})
	}
}

// TestForwardToLeader runs a leader and a standby. The standby serves every
// API request by forwarding it to the leader's internal listener over mTLS.
func TestForwardToLeader(t *testing.T) {
	homekit := pki.IntegrationIdentity("homekit")
	src := pkitest.Sources(t, pki.Core, homekit, "spiffe://vigo/admin")

	leaderSvc, _, _ := newService(t, "core-leader", true)
	leader, err := New(Options{TV: leaderSvc})
	if err != nil {
		t.Fatal(err)
	}
	leaderURL := pkitest.ServeTLS(t, src[pki.Core], AllowInternal, leader.Internal())
	waitConnected(t, leaderSvc)

	standbySvc, _, _ := newService(t, "core-standby", false)
	var lookups atomic.Int32
	standby, err := New(Options{
		TV: standbySvc,
		Leader: func(context.Context) (string, error) {
			lookups.Add(1)
			return strings.TrimPrefix(leaderURL, "https://"), nil
		},
		PeerTLS: src[pki.Core].ClientTLS(pki.Core),
	})
	if err != nil {
		t.Fatal(err)
	}
	standbyPublic := serveH2C(t, standby.Public())
	standbyInternal := pkitest.ServeTLS(t, src[pki.Core], AllowInternal, standby.Internal())
	ctx := context.Background()

	clients := map[string]corev1connect.TVServiceClient{
		"browser via the standby":     corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, standbyPublic))),
		"integration via the standby": corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(pkitest.Client(src[homekit], pki.Core), standbyInternal, connecthttp.WithGRPC()))),
	}
	for name, c := range clients {
		st, err := c.GetStatus(ctx, &corev1.GetStatusRequest{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.Status.Replica != "core-leader" || !st.Status.Leader {
			t.Errorf("%s: answered by %v", name, st.Status.Replica)
		}

		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		stream, err := c.WatchEvents(sctx, &corev1.WatchEventsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if msg, err := stream.Receive(); err != nil || msg.GetStatus().GetReplica() != "core-leader" {
			t.Fatalf("%s: first event = %v, %v", name, msg, err)
		}
		go c.SetArtMode(sctx, &corev1.SetArtModeRequest{On: false})
		got := false
		var streamErr error
		for {
			msg, err := stream.Receive()
			if err != nil {
				streamErr = err
				break
			}
			if s := msg.GetStatus(); s != nil && s.ArtMode == corev1.ArtModeState_ART_MODE_STATE_OFF {
				got = true
				break
			}
		}
		if errors.Is(streamErr, io.EOF) {
			streamErr = nil
		}
		if !got {
			t.Errorf("%s: no streamed update through the standby: %v", name, streamErr)
		}
		c.SetArtMode(sctx, &corev1.SetArtModeRequest{On: true})
		stream.Close()
		cancel()
	}
	if lookups.Load() == 0 {
		t.Error("leader address never looked up")
	}

	resp, err := http.Get(standbyPublic + "/art/SAM-S2702/thumbnail")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("thumbnail via the standby: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// A request already forwarded once is not forwarded again, even if the
	// browser forges the header on the public listener it is ignored.
	looped := corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(pkitest.Client(src[pki.Core], pki.Core), standbyInternal, connecthttp.WithGRPC())))
	lctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set(forwardedHeader, "core-x")
	if _, err := looped.GetStatus(lctx, &corev1.GetStatusRequest{}); connectCode(err) != connect.CodeUnavailable {
		t.Errorf("re-forwarded request: %v", err)
	}
	req, _ := http.NewRequest("POST", standbyPublic+"/vigo.core.v1.TVService/GetStatus", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(forwardedHeader, "forged")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Errorf("forged header on the public listener: %v %v", resp, err)
	}

	// Other identities are refused at the handshake, and the internal
	// listener serves nothing else.
	if _, err := pkitest.Client(src["spiffe://vigo/admin"], pki.Core).Get(standbyInternal + "/"); err == nil {
		t.Error("unknown identity accepted")
	}
	if resp, err := pkitest.Client(src[homekit], pki.Core).Get(standbyInternal + "/index.html"); err != nil || resp.StatusCode != 404 {
		t.Errorf("web UI on the internal listener: %v %v", resp, err)
	}
}

func TestNoLeaderElected(t *testing.T) {
	src := pkitest.Sources(t, pki.Core)
	e := newEnv(t, envOpts{standby: true, tweak: func(o *Options) {
		o.Leader = func(context.Context) (string, error) { return "", errors.New("none") }
		o.PeerTLS = src[pki.Core].ClientTLS(pki.Core)
	}})
	_, err := corev1connect.NewTVServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, e.url))).GetStatus(context.Background(), &corev1.GetStatusRequest{})
	if connectCode(err) != connect.CodeUnavailable {
		t.Errorf("err = %v", err)
	}
}

func TestWebUI(t *testing.T) {
	web := fstest.MapFS{
		"index.html":           {Data: []byte("<html>vigo</html>")},
		"assets/index-abc1.js": {Data: []byte("console.log(1)")},
		"manifest.webmanifest": {Data: []byte("{}")},
	}
	e := newEnv(t, envOpts{web: web})
	tests := []struct {
		path      string
		wantCode  int
		wantBody  string
		wantCache string
	}{
		{"/", 200, "<html>vigo</html>", "no-cache"},
		{"/gallery", 200, "<html>vigo</html>", "no-cache"},
		{"/tv/settings", 200, "<html>vigo</html>", "no-cache"},
		{"/assets/index-abc1.js", 200, "console.log(1)", "public, max-age=31536000, immutable"},
		{"/manifest.webmanifest", 200, "{}", "no-cache"},
		{"/assets/missing.js", 404, "", ""},
	}
	for _, tt := range tests {
		resp, err := http.Get(e.url + tt.path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tt.wantCode {
			t.Errorf("%s: status %d", tt.path, resp.StatusCode)
			continue
		}
		if tt.wantBody != "" && string(b) != tt.wantBody {
			t.Errorf("%s: body %q", tt.path, b)
		}
		if tt.wantCache != "" && resp.Header.Get("Cache-Control") != tt.wantCache {
			t.Errorf("%s: Cache-Control %q", tt.path, resp.Header.Get("Cache-Control"))
		}
	}

	resp, err := http.Post(e.url+"/gallery", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST to SPA route: %d", resp.StatusCode)
	}
}

func TestEmbeddedWebWithoutBuild(t *testing.T) {
	s, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Public().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
		t.Errorf("status = %d", rec.Code)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	e := newEnv(t, envOpts{})
	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(e.opsURL + path)
		if err != nil || resp.StatusCode != 200 {
			t.Errorf("%s: %v %v", path, resp, err)
		}
		if resp, _ := http.Get(e.url + path); resp != nil && resp.StatusCode == 200 && resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s served on the public listener", path)
		}
	}
	resp, err := http.Get(e.opsURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{
		`vigo_tv_requests_total{outcome="ok",request="dial_art"}`,
		`vigo_tv_connection_state{state="connected"} 1`,
		`vigo_tv_power_state{state="on"} 1`,
		"vigo_tv_request_duration_seconds_bucket",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("metrics missing %s", want)
		}
	}
}
