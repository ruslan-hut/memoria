package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ruslan/memoria/internal/domain"
)

// Service is what the handlers need; versioning.Service implements it, tests
// use a fake.
type Service interface {
	Ingest(ctx context.Context, versions []domain.Version) ([]string, error)
	List(ctx context.Context, objectType, objectUUID string) ([]domain.VersionSummary, error)
	Get(ctx context.Context, objectType, objectUUID, versionID string) (*domain.Version, error)
	Diff(ctx context.Context, objectType, objectUUID, fromID, toID string) (*domain.VersionDiff, error)
	Stats(ctx context.Context, days int) (*domain.Stats, error)
	Obfuscate(ctx context.Context, subject string) (*domain.ObfuscationResult, error)
	Search(ctx context.Context, q domain.SearchQuery) (*domain.SearchPage, error)
}

// VersionsHandler serves the versions, stats and subjects endpoints.
type VersionsHandler struct {
	svc          Service
	maxBatch     int
	maxStatsDays int
	logger       *slog.Logger
	now          func() time.Time
}

// NewVersionsHandler builds the handler. maxStatsDays caps the stats window;
// the retention period is the natural limit.
func NewVersionsHandler(svc Service, maxBatch, maxStatsDays int, logger *slog.Logger) *VersionsHandler {
	return &VersionsHandler{svc: svc, maxBatch: maxBatch, maxStatsDays: maxStatsDays, logger: logger, now: time.Now}
}

type ingestRequest struct {
	Versions []json.RawMessage `json:"versions"`
}

type rejectedVersion struct {
	Index     int    `json:"index"`
	VersionID string `json:"version_id,omitempty"`
	Error     string `json:"error"`
}

type ingestResponse struct {
	Accepted []string          `json:"accepted"`
	Rejected []rejectedVersion `json:"rejected"`
}

// Ingest stores a batch. Invalid versions are rejected one by one and the rest
// is stored: one malformed snapshot must not block the 1C queue. A storage
// failure fails the whole request, and 1C resends the batch — ingestion is
// idempotent by version_id.
func (h *VersionsHandler) Ingest(w http.ResponseWriter, r *http.Request) {
	var req ingestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", tooLarge.Limit))
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON: "+err.Error())
		return
	}

	if len(req.Versions) == 0 {
		writeError(w, http.StatusBadRequest, "EMPTY_BATCH", "versions: at least one version required")
		return
	}
	if len(req.Versions) > h.maxBatch {
		writeError(w, http.StatusRequestEntityTooLarge, "BATCH_TOO_LARGE", fmt.Sprintf("versions: at most %d per request, got %d", h.maxBatch, len(req.Versions)))
		return
	}

	resp := ingestResponse{Accepted: []string{}, Rejected: []rejectedVersion{}}
	valid := make([]domain.Version, 0, len(req.Versions))
	receivedAt := h.now().UTC()

	for i, raw := range req.Versions {
		var v domain.Version
		if err := json.Unmarshal(raw, &v); err != nil {
			resp.Rejected = append(resp.Rejected, rejectedVersion{Index: i, Error: "invalid version object: " + err.Error()})
			continue
		}
		if err := v.Validate(); err != nil {
			resp.Rejected = append(resp.Rejected, rejectedVersion{Index: i, VersionID: v.VersionID, Error: err.Error()})
			continue
		}
		v.ReceivedAt = receivedAt
		v.Obfuscated = false
		v.VersionID, v.ObjectUUID = strings.ToLower(v.VersionID), strings.ToLower(v.ObjectUUID)
		for j := range v.Subjects {
			v.Subjects[j] = strings.ToLower(v.Subjects[j])
		}
		valid = append(valid, v)
	}

	if len(valid) > 0 {
		stored, err := h.svc.Ingest(r.Context(), valid)
		if err != nil {
			h.logger.Error("ingest failed", slog.Int("versions", len(valid)), slog.String("error", err.Error()))
			writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "versions were not stored, resend the batch")
			return
		}
		resp.Accepted = stored
	}

	if len(resp.Rejected) > 0 {
		h.logger.Warn("versions rejected", slog.Int("rejected", len(resp.Rejected)), slog.Int("accepted", len(resp.Accepted)))
	}

	writeJSON(w, http.StatusOK, resp)
}

type listResponse struct {
	ObjectType string                  `json:"object_type"`
	ObjectUUID string                  `json:"object_uuid"`
	Versions   []domain.VersionSummary `json:"versions"`
}

// objectParams reads object_type and object_uuid from the path; on a
// malformed value it writes 400 and returns false.
func objectParams(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	objectType, objectUUID := chi.URLParam(r, "objectType"), strings.ToLower(chi.URLParam(r, "objectUUID"))
	if _, err := domain.ObjectClass(objectType); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_OBJECT", "object_type: "+err.Error())
		return "", "", false
	}
	if !domain.IsUUID(objectUUID) {
		writeError(w, http.StatusBadRequest, "INVALID_OBJECT", "object_uuid: must be a UUID")
		return "", "", false
	}
	return objectType, objectUUID, true
}

// List serves the version list of one object.
func (h *VersionsHandler) List(w http.ResponseWriter, r *http.Request) {
	objectType, objectUUID, ok := objectParams(w, r)
	if !ok {
		return
	}

	versions, err := h.svc.List(r.Context(), objectType, objectUUID)
	if err != nil {
		h.logger.Error("list versions failed", slog.String("object_uuid", objectUUID), slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "versions could not be read")
		return
	}

	writeJSON(w, http.StatusOK, listResponse{ObjectType: objectType, ObjectUUID: objectUUID, Versions: versions})
}

// Get serves one version.
func (h *VersionsHandler) Get(w http.ResponseWriter, r *http.Request) {
	objectType, objectUUID, ok := objectParams(w, r)
	if !ok {
		return
	}
	versionID := strings.ToLower(chi.URLParam(r, "versionID"))

	version, err := h.svc.Get(r.Context(), objectType, objectUUID, versionID)
	if errors.Is(err, domain.ErrVersionNotFound) {
		writeError(w, http.StatusNotFound, "VERSION_NOT_FOUND", "version not found or expired")
		return
	}
	if err != nil {
		h.logger.Error("get version failed", slog.String("version_id", versionID), slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "version could not be read")
		return
	}

	writeJSON(w, http.StatusOK, version)
}

// Diff serves the comparison of two versions of one object.
func (h *VersionsHandler) Diff(w http.ResponseWriter, r *http.Request) {
	objectType, objectUUID, ok := objectParams(w, r)
	if !ok {
		return
	}
	fromID, toID := strings.ToLower(r.URL.Query().Get("from")), strings.ToLower(r.URL.Query().Get("to"))
	if !domain.IsUUID(fromID) || !domain.IsUUID(toID) {
		writeError(w, http.StatusBadRequest, "INVALID_QUERY", "from and to: version_id required")
		return
	}

	diff, err := h.svc.Diff(r.Context(), objectType, objectUUID, fromID, toID)
	if errors.Is(err, domain.ErrVersionNotFound) {
		writeError(w, http.StatusNotFound, "VERSION_NOT_FOUND", err.Error()+" or expired")
		return
	}
	if err != nil {
		h.logger.Error("diff failed", slog.String("object_uuid", objectUUID), slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "versions could not be read")
		return
	}

	writeJSON(w, http.StatusOK, diff)
}

const (
	defaultSearchLimit = 100
	maxSearchLimit     = 1000
)

// Search serves versions of all objects for a period, newest first, in pages
// by cursor.
func (h *VersionsHandler) Search(w http.ResponseWriter, r *http.Request) {
	q, err := parseSearchQuery(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_QUERY", err.Error())
		return
	}

	page, err := h.svc.Search(r.Context(), q)
	if err != nil {
		h.logger.Error("search failed", slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "versions could not be read")
		return
	}

	writeJSON(w, http.StatusOK, page)
}

func parseSearchQuery(v url.Values) (domain.SearchQuery, error) {
	q := domain.SearchQuery{Limit: defaultSearchLimit}

	from, err := parsePeriodBound(v.Get("from"), false)
	if err != nil {
		return q, fmt.Errorf("from: %w", err)
	}
	to, err := parsePeriodBound(v.Get("to"), true)
	if err != nil {
		return q, fmt.Errorf("to: %w", err)
	}
	if !from.Before(to) {
		return q, errors.New("from must be before to")
	}
	q.From, q.To = from, to

	if t := v.Get("object_type"); t != "" {
		if _, err := domain.ObjectClass(t); err != nil {
			return q, fmt.Errorf("object_type: %w", err)
		}
		q.ObjectType = t
	}
	q.Title = strings.TrimSpace(v.Get("title"))
	for _, p := range []struct {
		name string
		dst  *string
	}{{"user", &q.UserUUID}, {"subject", &q.Subject}} {
		if s := strings.ToLower(v.Get(p.name)); s != "" {
			if !domain.IsUUID(s) {
				return q, fmt.Errorf("%s: must be a UUID", p.name)
			}
			*p.dst = s
		}
	}
	if m := v.Get("write_mode"); m != "" {
		if !domain.IsWriteMode(m) {
			return q, fmt.Errorf("write_mode: unknown value %q", m)
		}
		q.WriteMode = m
	}
	if s := v.Get("source"); s != "" {
		if !domain.IsSource(s) {
			return q, fmt.Errorf("source: unknown value %q", s)
		}
		q.Source = s
	}
	if d := v.Get("deleted"); d != "" {
		b, err := strconv.ParseBool(d)
		if err != nil {
			return q, errors.New("deleted: true or false")
		}
		q.DeletedOnly = b
	}
	if l := v.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxSearchLimit {
			return q, fmt.Errorf("limit: integer from 1 to %d", maxSearchLimit)
		}
		q.Limit = n
	}
	if c := v.Get("cursor"); c != "" {
		cur, err := domain.ParseSearchCursor(c)
		if err != nil {
			return q, fmt.Errorf("cursor: %w", err)
		}
		q.After = cur
	}
	return q, nil
}

// parsePeriodBound reads RFC 3339 with a zone or a UTC date. A date as the
// end of the period includes the whole day.
func parsePeriodBound(s string, end bool) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("required")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, errors.New("RFC 3339 with a zone or YYYY-MM-DD")
	}
	if end {
		d = d.AddDate(0, 0, 1)
	}
	return d, nil
}

const defaultStatsDays = 30

// Stats serves load measurements and storage size.
func (h *VersionsHandler) Stats(w http.ResponseWriter, r *http.Request) {
	days := defaultStatsDays
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > h.maxStatsDays {
			writeError(w, http.StatusBadRequest, "INVALID_QUERY", fmt.Sprintf("days: integer from 1 to %d", h.maxStatsDays))
			return
		}
		days = n
	}
	days = min(days, h.maxStatsDays)

	stats, err := h.svc.Stats(r.Context(), days)
	if err != nil {
		h.logger.Error("stats failed", slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "stats could not be read")
		return
	}

	writeJSON(w, http.StatusOK, stats)
}

// Obfuscate registers a subject and masks its stored versions.
func (h *VersionsHandler) Obfuscate(w http.ResponseWriter, r *http.Request) {
	subject := strings.ToLower(chi.URLParam(r, "subjectUUID"))
	if !domain.IsUUID(subject) {
		writeError(w, http.StatusBadRequest, "INVALID_SUBJECT", "subject_uuid: must be a UUID")
		return
	}

	res, err := h.svc.Obfuscate(r.Context(), subject)
	if err != nil {
		h.logger.Error("obfuscate failed", slog.String("subject_uuid", subject), slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "subject was not fully obfuscated, repeat the call")
		return
	}

	h.logger.Info("subject obfuscated",
		slog.String("subject_uuid", subject),
		slog.Bool("registered", res.Registered),
		slog.Int("versions_masked", res.Masked),
		slog.Int("versions_without_rule", res.WithoutRule))
	if res.WithoutRule > 0 {
		h.logger.Warn("versions of an obfuscated subject have no mask rule", slog.String("subject_uuid", subject), slog.Int("versions", res.WithoutRule))
	}

	writeJSON(w, http.StatusOK, res)
}
