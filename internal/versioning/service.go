// Package versioning is the business logic between the HTTP handlers and the
// repositories: ingest with masking by the subject registry, diff, stats and
// obfuscation.
package versioning

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	Search(ctx context.Context, q domain.SearchQuery) ([]domain.SearchRow, error)
	PreviousTitled(ctx context.Context, objectType, objectUUID string, seq int64) (*domain.Version, error)
	Retitle(ctx context.Context, objectType string, deleted bool, retitle func(*domain.Version) error) (int, error)
	AppliedTitleRules(ctx context.Context) (map[string][]string, error)
	SaveAppliedTitleRules(ctx context.Context, rules map[string][]string) error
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
	titler   *domain.Titler
	logger   *slog.Logger
	now      func() time.Time
}

// New builds the service.
func New(versions VersionStore, subjects SubjectStore, masker *domain.Masker, titler *domain.Titler, logger *slog.Logger) *Service {
	return &Service{versions: versions, subjects: subjects, masker: masker, titler: titler, logger: logger, now: time.Now}
}

// Ingest stores validated versions and returns the ids now stored. Versions
// of registered subjects are masked before they are written. A subject
// registered while the batch was being written is caught by a second pass
// over the batch, as is a resent version stored before its subject was
// registered: the pass masks every version of the batch not yet obfuscated.
func (s *Service) Ingest(ctx context.Context, versions []domain.Version) ([]string, error) {
	if err := s.assignTitles(ctx, versions); err != nil {
		return nil, err
	}

	subjects := batchSubjects(versions)

	if len(subjects) > 0 {
		registered, err := s.subjects.Registered(ctx, subjects)
		if err != nil {
			return nil, err
		}
		for i := range versions {
			if hasAny(versions[i].Subjects, registered) && !s.mask(&versions[i]) {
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
			res, err := s.versions.Mask(ctx, q, s.mask)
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

	res, err := s.versions.Mask(ctx, domain.MaskQuery{Subjects: []string{subject}}, s.mask)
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

// mask masks v by its rule and brings the title in line with the masked
// header. A version without a header (a tombstone) has its title masked whole
// when the title is built from a masked attribute.
func (s *Service) mask(v *domain.Version) bool {
	if !s.masker.Apply(v) {
		return false
	}
	if v.Header != nil {
		v.Title = s.titler.Title(v)
	} else {
		s.masker.MaskTitle(v, s.titler.Attrs(v.ObjectType))
	}
	return true
}

// assignTitles sets the title of every version of the batch. A version
// without a header (a tombstone) takes the title of the previous version of
// its object: from the batch when it is there, otherwise from storage. A
// tombstone that arrives before the previous version stays without a title.
func (s *Service) assignTitles(ctx context.Context, versions []domain.Version) error {
	for i := range versions {
		versions[i].Title = s.titler.Title(&versions[i])
	}
	for i := range versions {
		v := &versions[i]
		if v.Header != nil || !s.titler.Has(v.ObjectType) {
			continue
		}
		var prev *domain.Version
		for j := range versions {
			p := &versions[j]
			if p.Header != nil && p.Title != "" && p.ObjectType == v.ObjectType && p.ObjectUUID == v.ObjectUUID &&
				p.WriteSeq < v.WriteSeq && (prev == nil || p.WriteSeq > prev.WriteSeq) {
				prev = p
			}
		}
		if prev == nil {
			var err error
			if prev, err = s.versions.PreviousTitled(ctx, v.ObjectType, v.ObjectUUID, v.WriteSeq); err != nil {
				return err
			}
		}
		inheritTitle(v, prev)
		if prev != nil && prev.Obfuscated {
			s.masker.MaskTitle(v, s.titler.Attrs(v.ObjectType))
		}
	}
	return nil
}

// inheritTitle gives a tombstone the title of the previous version and, when
// 1C sent none, its subjects: the title may hold their personal data, and
// masking finds versions by subjects.
func inheritTitle(v, prev *domain.Version) {
	v.Title = ""
	if prev == nil {
		return
	}
	v.Title = prev.Title
	if len(v.Subjects) == 0 {
		v.Subjects = slices.Clone(prev.Subjects)
	}
}

// Search returns one page of versions across all objects. It reads one row
// past the limit to know whether there is a next page.
func (s *Service) Search(ctx context.Context, q domain.SearchQuery) (*domain.SearchPage, error) {
	if q.Limit <= 0 {
		return nil, errors.New("limit must be positive")
	}
	limit := q.Limit
	q.Limit++
	rows, err := s.versions.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	page := &domain.SearchPage{Versions: rows}
	if len(rows) > limit {
		page.Versions = rows[:limit]
		last := page.Versions[limit-1]
		page.NextCursor = domain.SearchCursor{WrittenAt: last.WrittenAt, VersionID: last.VersionID}.String()
	}
	return page, nil
}

// FillTitles retitles stored versions of every object type whose title rule
// differs from the one they were titled by: on the first start with titles
// all versions, later only types whose rule changed in the rules file.
// Versions with a header go first, so tombstones find the new titles of the
// versions before them.
func (s *Service) FillTitles(ctx context.Context) error {
	applied, err := s.versions.AppliedTitleRules(ctx)
	if err != nil {
		return err
	}
	types := s.titler.Types()
	for objectType := range applied {
		if !s.titler.Has(objectType) {
			// the rule was removed: titles by it are cleared
			types = append(types, objectType)
		}
	}
	for _, objectType := range types {
		attrs := s.titler.Attrs(objectType)
		if prev, ok := applied[objectType]; ok && slices.Equal(prev, attrs) {
			continue
		}
		start := s.now()
		withHeader, err := s.versions.Retitle(ctx, objectType, false, func(v *domain.Version) error {
			v.Title = s.titler.Title(v)
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", objectType, err)
		}
		tombstones, err := s.versions.Retitle(ctx, objectType, true, func(v *domain.Version) error {
			return s.retitleTombstone(ctx, v)
		})
		if err != nil {
			return fmt.Errorf("%s: %w", objectType, err)
		}
		if s.titler.Has(objectType) {
			applied[objectType] = attrs
		} else {
			delete(applied, objectType)
		}
		if err := s.versions.SaveAppliedTitleRules(ctx, applied); err != nil {
			return err
		}
		s.logger.Info("titles filled",
			slog.String("object_type", objectType),
			slog.Int("versions", withHeader),
			slog.Int("tombstones", tombstones),
			slog.Duration("duration", s.now().Sub(start)))
	}
	return nil
}

func (s *Service) retitleTombstone(ctx context.Context, v *domain.Version) error {
	if v.Header != nil {
		v.Title = s.titler.Title(v)
		return nil
	}
	if !s.titler.Has(v.ObjectType) {
		v.Title = ""
		return nil
	}
	prev, err := s.versions.PreviousTitled(ctx, v.ObjectType, v.ObjectUUID, v.WriteSeq)
	if err != nil {
		return err
	}
	inheritTitle(v, prev)
	if v.Obfuscated || prev != nil && prev.Obfuscated {
		s.masker.MaskTitle(v, s.titler.Attrs(v.ObjectType))
	}
	return nil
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
