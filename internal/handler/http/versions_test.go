package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ruslan/memoria/internal/domain"
)

const (
	testAPIKey       = "api-key"
	testObfuscateKey = "obfuscate-key"
	testDocUUID      = "8c99a689-05e0-49c4-bdc2-fe16c99a0532"
)

type fakeStore struct {
	inserted  []domain.Version
	insertErr error
}

func (f *fakeStore) InsertMany(_ context.Context, versions []domain.Version) ([]string, error) {
	if f.insertErr != nil {
		return nil, f.insertErr
	}
	ids := make([]string, 0, len(versions))
	for _, v := range versions {
		f.inserted = append(f.inserted, v)
		ids = append(ids, v.VersionID)
	}
	return ids, nil
}

func (f *fakeStore) ListByDocument(_ context.Context, docType, docUUID string) ([]domain.VersionSummary, error) {
	out := []domain.VersionSummary{}
	for _, v := range f.inserted {
		if v.DocType == docType && v.DocUUID == docUUID {
			out = append(out, domain.VersionSummary{N: len(out) + 1, VersionID: v.VersionID, WriteSeq: v.WriteSeq})
		}
	}
	return out, nil
}

func (f *fakeStore) Get(_ context.Context, docType, docUUID, versionID string) (*domain.Version, error) {
	for i := range f.inserted {
		v := f.inserted[i]
		if v.DocType == docType && v.DocUUID == docUUID && v.VersionID == versionID {
			return &v, nil
		}
	}
	return nil, domain.ErrVersionNotFound
}

func newTestRouter(store VersionStore) http.Handler {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewRouter(RouterDeps{
		Keys:         NewKeyStore([]string{testAPIKey}, []string{testObfuscateKey}),
		Versions:     NewVersionsHandler(store, 3, logger),
		Ping:         func(context.Context) error { return nil },
		MaxBodyBytes: 1 << 20,
		Logger:       logger,
	})
}

func validVersion(id string, seq int64) map[string]any {
	return map[string]any{
		"version_id": id,
		"doc_type":   "РасходнаяНакладная",
		"doc_uuid":   testDocUUID,
		"written_at": "2026-09-17T12:34:56.789Z",
		"write_seq":  seq,
		"user":       map[string]string{"uuid": "9ceee8a3-7eb0-44c4-90a0-019d2fba5577", "name": "Оператор"},
		"source":     "client",
		"write_mode": "post",
		"hash":       strings.Repeat("a", 64),
		"header":     map[string]any{"Номер": "16880", "Проведен": true},
		"tables":     map[string]any{"Товары": []any{map[string]any{"LineNumber": 1, "Количество": 2}}},
	}
}

func do(t *testing.T, h http.Handler, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if key != "" {
		req.Header.Set(apiKeyHeader, key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestIngestRequiresWriteScope(t *testing.T) {
	h := newTestRouter(&fakeStore{})
	body := map[string]any{"versions": []any{validVersion("ce0615db-721e-46ff-816d-1a819c78d709", 1)}}

	if rec := do(t, h, http.MethodPost, "/api/v1/versions", "", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no key: got %d, want 401", rec.Code)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/versions", testObfuscateKey, body); rec.Code != http.StatusForbidden {
		t.Fatalf("obfuscate key: got %d, want 403", rec.Code)
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/versions", testAPIKey, body); rec.Code != http.StatusOK {
		t.Fatalf("api key: got %d, want 200: %s", rec.Code, rec.Body)
	}
}

func TestIngestRejectsInvalidAndStoresValid(t *testing.T) {
	store := &fakeStore{}
	h := newTestRouter(store)

	bad := validVersion("not-a-uuid", 0)
	body := map[string]any{"versions": []any{validVersion("ce0615db-721e-46ff-816d-1a819c78d709", 1), bad}}

	rec := do(t, h, http.MethodPost, "/api/v1/versions", testAPIKey, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}

	var resp ingestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Accepted) != 1 || len(resp.Rejected) != 1 {
		t.Fatalf("accepted %v rejected %v", resp.Accepted, resp.Rejected)
	}
	if resp.Rejected[0].Index != 1 || !strings.Contains(resp.Rejected[0].Error, "version_id") || !strings.Contains(resp.Rejected[0].Error, "write_seq") {
		t.Fatalf("unexpected rejection: %+v", resp.Rejected[0])
	}
	if len(store.inserted) != 1 {
		t.Fatalf("stored %d versions, want 1", len(store.inserted))
	}
}

func TestIngestBatchLimitAndStorageFailure(t *testing.T) {
	versions := []any{}
	for i := 0; i < 4; i++ {
		versions = append(versions, validVersion("ce0615db-721e-46ff-816d-1a819c78d709", int64(i+1)))
	}
	h := newTestRouter(&fakeStore{})
	if rec := do(t, h, http.MethodPost, "/api/v1/versions", testAPIKey, map[string]any{"versions": versions}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("batch over limit: got %d, want 413", rec.Code)
	}

	h = newTestRouter(&fakeStore{insertErr: errors.New("mongo down")})
	body := map[string]any{"versions": versions[:1]}
	if rec := do(t, h, http.MethodPost, "/api/v1/versions", testAPIKey, body); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage failure: got %d, want 503", rec.Code)
	}
}

func TestTombstoneNeedsNoBody(t *testing.T) {
	v := validVersion("ce0615db-721e-46ff-816d-1a819c78d709", 5)
	delete(v, "header")
	delete(v, "tables")
	v["deleted"] = true
	v["write_mode"] = "delete"

	rec := do(t, newTestRouter(&fakeStore{}), http.MethodPost, "/api/v1/versions", testAPIKey, map[string]any{"versions": []any{v}})
	var resp ingestResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusOK || len(resp.Accepted) != 1 {
		t.Fatalf("tombstone: got %d %s", rec.Code, rec.Body)
	}
}

func TestListAndGet(t *testing.T) {
	store := &fakeStore{}
	h := newTestRouter(store)
	id := "ce0615db-721e-46ff-816d-1a819c78d709"
	do(t, h, http.MethodPost, "/api/v1/versions", testAPIKey, map[string]any{"versions": []any{validVersion(id, 1)}})

	base := "/api/v1/documents/%D0%A0%D0%B0%D1%81%D1%85%D0%BE%D0%B4%D0%BD%D0%B0%D1%8F%D0%9D%D0%B0%D0%BA%D0%BB%D0%B0%D0%B4%D0%BD%D0%B0%D1%8F/" + testDocUUID + "/versions"

	rec := do(t, h, http.MethodGet, base, testAPIKey, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), id) {
		t.Fatalf("list: got %d %s", rec.Code, rec.Body)
	}

	if rec := do(t, h, http.MethodGet, base+"/"+id, testAPIKey, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "16880") {
		t.Fatalf("get: got %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodGet, base+"/00000000-0000-0000-0000-000000000000", testAPIKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get missing: got %d, want 404", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, base, testObfuscateKey, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("list with obfuscate key: got %d, want 403", rec.Code)
	}
}
