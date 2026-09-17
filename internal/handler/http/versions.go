package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ruslan/memoria/internal/domain"
)

// VersionStore is the storage the handlers need; the MongoDB repository
// implements it, tests use a fake.
type VersionStore interface {
	InsertMany(ctx context.Context, versions []domain.Version) ([]string, error)
	ListByDocument(ctx context.Context, docType, docUUID string) ([]domain.VersionSummary, error)
	Get(ctx context.Context, docType, docUUID, versionID string) (*domain.Version, error)
}

type VersionsHandler struct {
	store    VersionStore
	maxBatch int
	logger   *slog.Logger
	now      func() time.Time
}

func NewVersionsHandler(store VersionStore, maxBatch int, logger *slog.Logger) *VersionsHandler {
	return &VersionsHandler{store: store, maxBatch: maxBatch, logger: logger, now: time.Now}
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
		valid = append(valid, v)
	}

	if len(valid) > 0 {
		stored, err := h.store.InsertMany(r.Context(), valid)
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
	DocType  string                  `json:"doc_type"`
	DocUUID  string                  `json:"doc_uuid"`
	Versions []domain.VersionSummary `json:"versions"`
}

func (h *VersionsHandler) List(w http.ResponseWriter, r *http.Request) {
	docType, docUUID := chi.URLParam(r, "docType"), chi.URLParam(r, "docUUID")

	versions, err := h.store.ListByDocument(r.Context(), docType, docUUID)
	if err != nil {
		h.logger.Error("list versions failed", slog.String("doc_uuid", docUUID), slog.String("error", err.Error()))
		writeError(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "versions could not be read")
		return
	}

	writeJSON(w, http.StatusOK, listResponse{DocType: docType, DocUUID: docUUID, Versions: versions})
}

func (h *VersionsHandler) Get(w http.ResponseWriter, r *http.Request) {
	docType, docUUID, versionID := chi.URLParam(r, "docType"), chi.URLParam(r, "docUUID"), chi.URLParam(r, "versionID")

	version, err := h.store.Get(r.Context(), docType, docUUID, versionID)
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
