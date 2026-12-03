// Package versioning is the business logic between the HTTP handlers and the
// repositories: ingest with masking by the subject registry, diff, stats and
// obfuscation.
package versioning

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ruslan/memoria/internal/domain"
)

// VersionStore is the versions collection.
type VersionStore interface {
	InsertMany(ctx context.Context, versions []domain.Version) ([]string, error)
	ListByObject(ctx context.Context, objectType, objectUUID string) ([]domain.VersionSummary, error)
	Get(ctx context.Context, objectType, objectUUID, versionID string) (*domain.Version, error)
	Mask(ctx context.Context, q domain.MaskQuery, apply func(*domain.Version) bool) (domain.MaskResult, error)
	Stats(ctx context.Context, since time.Time) (*domain.Stats, error)
}

// SubjectStore is the registry of obfuscated subjects.
type SubjectStore interface {
	Register(ctx context.Context, uuid string, at time.Time) (time.Time, bool, error)
	Registered(ctx context.Context, uuids []string) (map[string]bool, error)
	Count(ctx context.Context) (int64, error)
}

// Service implements the API operations.
type Service struct {
	versions VersionStore
	subjects SubjectStore
	masker   *domain.Masker
	logger   *slog.Logger
	now      func() time.Time
}

// New builds the service.
func New(versions VersionStore, subjects SubjectStore, masker *domain.Masker, logger *slog.Logger) *Service {
	return &Service{versions: versions, subjects: subjects, masker: masker, logger: logger, now: time.Now}
}

// Ingest stores validated versions and returns the ids now stored. Versions
// of registered subjects are masked before they are written. A subject
// registered while the batch was being written is caught by a second pass
// over the batch, as is a resent version stored before its subject was
// registered: the pass masks every version of the batch not yet obfuscated.
func (s *Service) Ingest(ctx context.Context, versions []domain.Version) ([]string, error) {
	subjects := batchSubjects(versions)

	if len(subjects) > 0 {
		registered, err := s.subjects.Registered(ctx, subjects)
		if err != nil {
			return nil, err
		}
		for i := range versions {
			if hasAny(versions[i].Subjects, registered) && !s.masker.Apply(&versions[i]) {
				// stored as is: the config misses a rule for this type
				s.logger.Warn("version of an obfuscated subject has no mask rule",
					slog.String("object_type", versions[i].ObjectType),
					slog.String("version_id", versions[i].VersionID))
			}
		}
	}

	stored, err := s.versions.InsertMany(ctx, versions)
	if err != nil {
		return nil, err
	}

	if len(subjects) > 0 {
		registered, err := s.subjects.Registered(ctx, subjects)
		if err != nil {
			return nil, err
		}
		if len(registered) > 0 {
			q := domain.MaskQuery{Subjects: keys(registered), VersionIDs: stored, OnlyUnmasked: true}
			res, err := s.versions.Mask(ctx, q, s.masker.Apply)
			if err != nil {
				return nil, err
			}
			if res.Masked > 0 {
				s.logger.Info("versions masked after insert", slog.Int("versions", res.Masked))
			}
		}
	}

	return stored, nil
}

// List returns version summaries of one object.
func (s *Service) List(ctx context.Context, objectType, objectUUID string) ([]domain.VersionSummary, error) {
	return s.versions.ListByObject(ctx, objectType, objectUUID)
}

// Get returns one version.
func (s *Service) Get(ctx context.Context, objectType, objectUUID, versionID string) (*domain.Version, error) {
	return s.versions.Get(ctx, objectType, objectUUID, versionID)
}

// Diff compares two versions of one object.
func (s *Service) Diff(ctx context.Context, objectType, objectUUID, fromID, toID string) (*domain.VersionDiff, error) {
	from, err := s.versions.Get(ctx, objectType, objectUUID, fromID)
	if err != nil {
		return nil, fmt.Errorf("from: %w", err)
	}
	to, err := s.versions.Get(ctx, objectType, objectUUID, toID)
	if err != nil {
		return nil, fmt.Errorf("to: %w", err)
	}
	return domain.Diff(from, to), nil
}

// Stats summarises the last days, counted in whole UTC days including today.
func (s *Service) Stats(ctx context.Context, days int) (*domain.Stats, error) {
	if days <= 0 {
		return nil, errors.New("days must be positive")
	}
	today := s.now().UTC().Truncate(24 * time.Hour)
	since := today.AddDate(0, 0, -(days - 1))

	stats, err := s.versions.Stats(ctx, since)
	if err != nil {
		return nil, err
	}
	stats.Days = days

	n, err := s.subjects.Count(ctx)
	if err != nil {
		return nil, err
	}
	stats.Storage.Subjects = n

	return stats, nil
}

// Obfuscate registers the subject, so versions arriving later are masked on
// ingest, then masks every stored version of the subject. It is idempotent
// and re-applies the current rules, so a rule added to the config reaches old
// versions by calling it again.
func (s *Service) Obfuscate(ctx context.Context, subject string) (*domain.ObfuscationResult, error) {
	registeredAt, created, err := s.subjects.Register(ctx, subject, s.now())
	if err != nil {
		return nil, err
	}

	res, err := s.versions.Mask(ctx, domain.MaskQuery{Subjects: []string{subject}}, s.masker.Apply)
	if err != nil {
		return nil, err
	}

	return &domain.ObfuscationResult{
		SubjectUUID:  subject,
		RegisteredAt: registeredAt,
		Registered:   created,
		MaskResult:   res,
	}, nil
}

func batchSubjects(versions []domain.Version) []string {
	seen := map[string]bool{}
	var out []string
	for i := range versions {
		for _, s := range versions[i].Subjects {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func hasAny(subjects []string, registered map[string]bool) bool {
	for _, s := range subjects {
		if registered[s] {
			return true
		}
	}
	return false
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
