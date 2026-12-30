package lineage

import (
	"context"
	"github.com/marmotdata/plugin-sdk/mrn"
	"time"

	validator "github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/rs/zerolog/log"
)

// LineageChangeObserver is notified when lineage edges are created or deleted.
// Observers must be registered via SetLineageChangeObserver before any lineage
// mutations occur (i.e., during server initialization, before Start is called).
type LineageChangeObserver interface {
	OnEdgeCreated(ctx context.Context, sourceMRN, targetMRN, edgeType string)
	OnEdgeDeleted(ctx context.Context, sourceMRN, targetMRN string)
}

// EdgeObserver hears of every edge that is added or removed once that is saved, also of those nobody is notified of, such as a read observed for the first time. The edges that go with a deleted asset are part of its deletion. It is called from inside the write, so it must return at once.
type EdgeObserver interface {
	LineageChanged(ctx context.Context, sourceMRN, targetMRN string, created bool)
}

// telling runs what an observer does on a changed edge, which is saved by then.
func telling(tell func()) {
	defer fault.Caught(nil, "Telling of a changed edge failed")
	tell()
}

type Service interface {
	// GetAssetLineage returns the lineage around an asset as it is shown: a partition's links are its table's. FindEdge reads a stored edge.
	GetAssetLineage(ctx context.Context, assetID string, limit int, direction string) (*LineageResponse, error)
	CreateDirectLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string) (string, error)
	// CreateDeclaredLineage is CreateDirectLineage that also records who declared the edge and any column-level mappings.
	CreateDeclaredLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string, declaredBy string, columnLineage []ColumnEdge) (string, error)
	// DeclareLineage is CreateDeclaredLineage that also says whether the edge was already there and whether this declarer took it over from another.
	DeclareLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string, declaredBy string, columnLineage []ColumnEdge) (DeclareOutcome, error)
	// DeclareLineages is DeclareLineage for up to MaxDeclared edges at once, with their MRNs resolved.
	DeclareLineages(ctx context.Context, edges []Declared, declaredBy string, alongside func(*pgx.Batch, []Declaration)) ([]Declaration, error)
	BatchObservedLineage(ctx context.Context, edges []ObservedEdge) error
	EdgeExists(ctx context.Context, source, target string) (bool, error)
	// FindEdge returns the stored edge of a type between two assets, or nil when there is none.
	FindEdge(ctx context.Context, source, target, edgeType string) (*LineageEdge, error)
	DeleteDirectLineage(ctx context.Context, edgeID string) error
	// SettleLinks has decide say of each declared link between two assets whose it is now or that it is gone, and returns those that went.
	SettleLinks(ctx context.Context, source, target string, decide func(pgx.Tx, []Said) error) ([]Said, error)
	// LinksLeft finds the links that bear declaredBy's name, join the assets of the sent ones and say something else.
	LinksLeft(ctx context.Context, sent []Declared, declaredBy string) ([]Declared, error)
	// LinksSentBy finds the links that have the key of a sender.
	LinksSentBy(ctx context.Context, sender string) ([]Declared, error)
	GetDirectLineage(ctx context.Context, edgeID string) (*LineageEdge, error)
	GetImmediateNeighbors(ctx context.Context, assetMRN string, direction string) ([]string, error)
	SetLineageChangeObserver(observer LineageChangeObserver)
	// SetEdgeObserver registers what hears of every edge added or removed. Call it before anything can change lineage.
	SetEdgeObserver(observer EdgeObserver)
	ProcessOpenLineageEvent(ctx context.Context, event *RunEvent, createdBy string) error
	StoreRunHistory(ctx context.Context, entry *RunHistoryEntry) error
}

type Logger interface {
	Info(msg string, fields ...interface{})
	Error(msg string, err error, fields ...interface{})
}

type MetricsClient interface {
	Count(name string, value int64, tags ...string)
	Timing(name string, value time.Duration, tags ...string)
}

type service struct {
	repo            Repository
	validator       *validator.Validate
	metrics         MetricsClient
	assetSvc        asset.Service
	lineageObserver LineageChangeObserver
	edgeObserver    EdgeObserver
}

type ServiceOption func(*service)

func NewService(repo Repository, assetSvc asset.Service, opts ...ServiceOption) Service {
	s := &service{
		repo:      repo,
		validator: validator.New(),
		assetSvc:  assetSvc,
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

func WithMetrics(metrics MetricsClient) ServiceOption {
	return func(s *service) {
		s.metrics = metrics
	}
}

func (s *service) GetAssetLineage(ctx context.Context, assetID string, limit int, direction string) (*LineageResponse, error) {
	return s.repo.GetAssetLineage(ctx, assetID, limit, direction)
}

func (s *service) GetDirectLineage(ctx context.Context, edgeID string) (*LineageEdge, error) {
	return s.repo.GetDirectLineage(ctx, edgeID)
}

func (s *service) CreateDirectLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string) (string, error) {
	return s.CreateDeclaredLineage(ctx, sourceMRN, targetMRN, lineageType, jobMRN, "", nil)
}

// resolve turns MRNs from callers, in either form or carrying a host hint, into the MRNs of the assets they name. Without an asset service it only canonicalises.
func (s *service) resolve(ctx context.Context, mrns ...string) ([]string, error) {
	if s.assetSvc == nil {
		out := make([]string, len(mrns))
		for i, m := range mrns {
			out[i] = mrn.MustCanonical(m)
		}
		return out, nil
	}
	return s.assetSvc.ResolveMRNs(ctx, mrns)
}

func (s *service) CreateDeclaredLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string, declaredBy string, columnLineage []ColumnEdge) (string, error) {
	outcome, err := s.DeclareLineage(ctx, sourceMRN, targetMRN, lineageType, jobMRN, declaredBy, columnLineage)
	return outcome.EdgeID, err
}

func (s *service) DeclareLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string, declaredBy string, columnLineage []ColumnEdge) (DeclareOutcome, error) {
	refs := []string{sourceMRN, targetMRN}
	if jobMRN != "" {
		refs = append(refs, jobMRN)
	}
	resolved, err := s.resolve(ctx, refs...)
	if err != nil {
		return DeclareOutcome{}, err
	}
	sourceMRN, targetMRN = resolved[0], resolved[1]
	if jobMRN != "" {
		jobMRN = resolved[2]
	}

	outcome, err := s.repo.CreateDeclaredLineage(ctx, sourceMRN, targetMRN, lineageType, jobMRN, declaredBy, columnLineage)
	if err != nil {
		return DeclareOutcome{}, err
	}

	if !outcome.Existed && s.lineageObserver != nil {
		telling(func() { s.lineageObserver.OnEdgeCreated(ctx, sourceMRN, targetMRN, lineageType) })
	}
	if !outcome.Existed && s.edgeObserver != nil {
		telling(func() { s.edgeObserver.LineageChanged(ctx, sourceMRN, targetMRN, true) })
	}

	return outcome, nil
}

func (s *service) DeleteDirectLineage(ctx context.Context, edgeID string) error {
	var sourceMRN, targetMRN string
	if s.lineageObserver != nil || s.edgeObserver != nil {
		edge, err := s.repo.GetDirectLineage(ctx, edgeID)
		if err != nil {
			log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to get edge details before deletion")
		} else if edge != nil {
			sourceMRN = edge.Source
			targetMRN = edge.Target
		}
	}

	if err := s.repo.DeleteDirectLineage(ctx, edgeID); err != nil {
		return err
	}

	if sourceMRN != "" && targetMRN != "" {
		s.tellDeleted(ctx, sourceMRN, targetMRN)
	}

	return nil
}

func (s *service) tellDeleted(ctx context.Context, sourceMRN, targetMRN string) {
	if s.lineageObserver != nil {
		telling(func() { s.lineageObserver.OnEdgeDeleted(ctx, sourceMRN, targetMRN) })
	}
	if s.edgeObserver != nil {
		telling(func() { s.edgeObserver.LineageChanged(ctx, sourceMRN, targetMRN, false) })
	}
}

func (s *service) EdgeExists(ctx context.Context, source, target string) (bool, error) {
	resolved, err := s.resolve(ctx, source, target)
	if err != nil {
		return false, err
	}
	return s.repo.EdgeExists(ctx, resolved[0], resolved[1])
}

func (s *service) FindEdge(ctx context.Context, source, target, edgeType string) (*LineageEdge, error) {
	resolved, err := s.resolve(ctx, source, target)
	if err != nil {
		return nil, err
	}
	return s.repo.FindEdge(ctx, resolved[0], resolved[1], edgeType)
}

func (s *service) BatchObservedLineage(ctx context.Context, edges []ObservedEdge) error {
	refs := make([]string, 0, len(edges)*2)
	for _, e := range edges {
		refs = append(refs, e.Source, e.Target)
	}
	resolved, err := s.resolve(ctx, refs...)
	if err != nil {
		return err
	}
	out := make([]ObservedEdge, len(edges))
	for i, e := range edges {
		e.Source, e.Target = resolved[2*i], resolved[2*i+1]
		out[i] = e
	}
	added, err := s.repo.BatchObservedLineage(ctx, out)
	if err != nil {
		return err
	}
	if s.edgeObserver != nil {
		for _, e := range added {
			telling(func() { s.edgeObserver.LineageChanged(ctx, e.Source, e.Target, true) })
		}
	}
	return nil
}

func (s *service) GetImmediateNeighbors(ctx context.Context, assetMRN string, direction string) ([]string, error) {
	resolved, err := s.resolve(ctx, assetMRN)
	if err != nil {
		return nil, err
	}
	return s.repo.GetImmediateNeighbors(ctx, resolved[0], direction)
}

// SetLineageChangeObserver registers an observer for lineage mutations.
// Must be called during initialization before any lineage operations begin.
func (s *service) SetLineageChangeObserver(observer LineageChangeObserver) {
	s.lineageObserver = observer
}

func (s *service) SetEdgeObserver(observer EdgeObserver) {
	s.edgeObserver = observer
}

func (s *service) StoreRunHistory(ctx context.Context, entry *RunHistoryEntry) error {
	return s.repo.StoreRunHistory(ctx, entry)
}
