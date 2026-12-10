// Package integration serves vigo.integration.v1.IntegrationService:
// leadership for integration replicas, the endpoint registry and their
// persisted state. The caller's kind always comes from its certificate's URI
// SAN (spiffe://vigo/integration/<kind>), never from the request.
package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"time"

	"connectrpc.com/connect/v2"

	integrationv1 "github.com/yuha0/vigo/gen/go/vigo/integration/v1"
	"github.com/yuha0/vigo/gen/go/vigo/integration/v1/integrationv1connect"
	"github.com/yuha0/vigo/internal/db"
	"github.com/yuha0/vigo/internal/metrics"
	"github.com/yuha0/vigo/internal/pki"
)

const (
	maxValueBytes    = 1 << 20
	maxInstanceBytes = 200
)

var keyPattern = regexp.MustCompile(`^[-._a-zA-Z0-9]{1,200}$`)

type Options struct {
	DB      *db.DB
	Metrics *metrics.Metrics
	Log     *slog.Logger
	// RetryPeriod spaces a standby's attempts to take the lock;
	// CheckInterval spaces liveness checks of a leader's session.
	RetryPeriod   time.Duration
	CheckInterval time.Duration
}

type Service struct {
	opts Options
	log  *slog.Logger
}

var _ integrationv1connect.IntegrationServiceHandler = (*Service)(nil)

func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.RetryPeriod <= 0 {
		o.RetryPeriod = 2 * time.Second
	}
	if o.CheckInterval <= 0 {
		o.CheckInterval = 5 * time.Second
	}
	return &Service{opts: o, log: o.Log}
}

// caller returns the integration kind and identity of the authenticated
// peer.
func caller(ctx context.Context) (kind, identity string, err error) {
	id, ok := pki.Peer(ctx)
	if !ok {
		return "", "", connect.NewError(connect.CodeUnauthenticated, "no client certificate")
	}
	kind, ok = pki.IntegrationKind(id)
	if !ok {
		return "", "", connect.Errorf(connect.CodePermissionDenied, "%s is not an integration identity", id)
	}
	return kind, id, nil
}

func hashLease(lease string) []byte {
	sum := sha256.Sum256([]byte(lease))
	return sum[:]
}

func dbError(err error) error {
	switch {
	case errors.Is(err, db.ErrNotLeader):
		return connect.NewError(connect.CodeFailedPrecondition, "the lease is not the current leadership of this kind")
	case errors.Is(err, db.ErrVersionMismatch):
		return connect.NewError(connect.CodeAborted, "the stored version differs from expected_version")
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err.Error()).WithCause(err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err.Error()).WithCause(err)
	}
	return connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
}

// AcquireLeadership backs the stream with an advisory lock for the kind on
// its own database session: STANDBY first, LEADER once the lock is taken,
// and the stream ends when the session dies or the client goes away.
func (s *Service) AcquireLeadership(ctx context.Context, req *integrationv1.AcquireLeadershipRequest, stream integrationv1connect.IntegrationServiceAcquireLeadershipServerStream) error {
	kind, identity, err := caller(ctx)
	if err != nil {
		return err
	}
	instance := req.Instance
	if len(instance) > maxInstanceBytes {
		return connect.NewError(connect.CodeInvalidArgument, "instance is too long")
	}
	log := s.log.With("kind", kind, "instance", instance)

	conn, err := s.opts.DB.Dedicated(ctx)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	lock := s.opts.DB.IntegrationLock(kind)
	defer db.Release(conn, lock)

	if err := stream.Send(&integrationv1.AcquireLeadershipResponse{Role: integrationv1.Role_ROLE_STANDBY}); err != nil {
		return err
	}
	for {
		ok, err := db.TryLock(ctx, conn, lock)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.opts.RetryPeriod):
		}
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return connect.NewError(connect.CodeInternal, err.Error()).WithCause(err)
	}
	lease := base64.RawURLEncoding.EncodeToString(raw)
	leaseHash := hashLease(lease)
	if err := s.opts.DB.ClaimIntegration(ctx, conn, kind, instance, identity, leaseHash); err != nil {
		return connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	if s.opts.Metrics != nil {
		g := s.opts.Metrics.IntegrationLeader.WithLabelValues(kind)
		g.Set(1)
		defer g.Set(0)
	}
	log.Info("integration leader elected")
	if err := stream.Send(&integrationv1.AcquireLeadershipResponse{Role: integrationv1.Role_ROLE_LEADER, Lease: lease}); err != nil {
		return err
	}

	t := time.NewTicker(s.opts.CheckInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Info("integration leader stream ended")
			return nil
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, s.opts.CheckInterval)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				log.Error("integration leadership session lost", "err", err)
				return connect.NewError(connect.CodeUnavailable, "the database session backing this leadership was lost")
			}
			if err := s.opts.DB.TouchIntegration(ctx, kind, leaseHash); err != nil && ctx.Err() == nil {
				log.Warn("update integration last_seen", "err", err)
			}
		}
	}
}

func (s *Service) Register(ctx context.Context, req *integrationv1.RegisterRequest) (*integrationv1.RegisterResponse, error) {
	kind, _, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(req.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "endpoint must be an https:// base URL, e.g. https://198.51.100.21:8081")
	}
	if err := s.opts.DB.RegisterEndpoint(ctx, kind, hashLease(req.Lease), u.Scheme+"://"+u.Host); err != nil {
		return nil, dbError(err)
	}
	s.log.Info("integration registered", "kind", kind, "endpoint", u.Host)
	return &integrationv1.RegisterResponse{}, nil
}

func (s *Service) ListState(ctx context.Context, _ *integrationv1.ListStateRequest) (*integrationv1.ListStateResponse, error) {
	kind, _, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	items, err := s.opts.DB.ListState(ctx, kind)
	if err != nil {
		return nil, dbError(err)
	}
	out := make([]*integrationv1.StateItem, len(items))
	for i, it := range items {
		out[i] = &integrationv1.StateItem{Key: it.Key, Value: it.Value, Version: it.Version}
	}
	return &integrationv1.ListStateResponse{Items: out}, nil
}

func checkKey(key string) error {
	if !keyPattern.MatchString(key) {
		return connect.NewError(connect.CodeInvalidArgument, "key must match [-._a-zA-Z0-9]{1,200}")
	}
	return nil
}

func (s *Service) PutState(ctx context.Context, req *integrationv1.PutStateRequest) (*integrationv1.PutStateResponse, error) {
	kind, _, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req
	if err := checkKey(m.Key); err != nil {
		return nil, err
	}
	if len(m.Value) > maxValueBytes {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "value is larger than %d bytes", maxValueBytes)
	}
	if m.ExpectedVersion < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "expected_version must not be negative")
	}
	v, err := s.opts.DB.PutState(ctx, kind, hashLease(m.Lease), m.Key, m.Value, m.ExpectedVersion)
	if err != nil {
		return nil, dbError(err)
	}
	return &integrationv1.PutStateResponse{Version: v}, nil
}

func (s *Service) DeleteState(ctx context.Context, req *integrationv1.DeleteStateRequest) (*integrationv1.DeleteStateResponse, error) {
	kind, _, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkKey(req.Key); err != nil {
		return nil, err
	}
	if err := s.opts.DB.DeleteState(ctx, kind, hashLease(req.Lease), req.Key); err != nil {
		return nil, dbError(err)
	}
	return &integrationv1.DeleteStateResponse{}, nil
}
