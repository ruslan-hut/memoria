package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ruslan/memoria/internal/domain"
)

const (
	testAPIKey       = "api-key"
	testObfuscateKey = "obfuscate-key"
	testObjectUUID   = "8c99a689-05e0-49c4-bdc2-fe16c99a0532"
	testSubject      = "9ceee8a3-7eb0-44c4-90a0-019d2fba5577"
	testInvoice      = "Документ.РасходнаяНакладная"
	versionOne       = "ce0615db-721e-46ff-816d-1a819c78d709"
	versionTwo       = "de0615db-721e-46ff-816d-1a819c78d709"
)

type fakeService struct {
	inserted   []domain.Version
	err        error
	statsDays  int
	obfuscated string
}

func (f *fakeService) Ingest(_ context.Context, versions []domain.Version) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	ids := make([]string, 0, len(versions))
	for _, v := range versions {
		f.inserted = append(f.inserted, v)
		ids = append(ids, v.VersionID)
	}
	return ids, nil
}

func (f *fakeService) List(_ context.Context, objectType, objectUUID string) ([]domain.VersionSummary, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := []domain.VersionSummary{}
	for _, v := range f.inserted {
		if v.ObjectType == objectType && v.ObjectUUID == objectUUID {
			s := v.Summary()
			s.N = len(out) + 1
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeService) Get(_ context.Context, objectType, objectUUID, versionID string) (*domain.Version, error) {
	if f.err != nil {
		return nil, f.err
	}
	for i := range f.inserted {
		v := f.inserted[i]
		if v.ObjectType == objectType && v.ObjectUUID == objectUUID && v.VersionID == versionID {
			return &v, nil
		}
	}
	return nil, domain.ErrVersionNotFound
}

func (f *fakeService) Diff(ctx context.Context, objectType, objectUUID, fromID, toID string) (*domain.VersionDiff, error) {
	from, err := f.Get(ctx, objectType, objectUUID, fromID)
	if err != nil {
		return nil, fmt.Errorf("from: %w", err)
	}
	to, err := f.Get(ctx, objectType, objectUUID, toID)
	if err != nil {
		return nil, fmt.Errorf("to: %w", err)
	}
	return domain.Diff(from, to), nil
}

func (f *fakeService) Stats(_ context.Context, days int) (*domain.Stats, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.statsDays = days
	return &domain.Stats{Days: days, Daily: []domain.DailyCount{}, ByType: []domain.TypeStats{}}, nil
}

func (f *fakeService) Obfuscate(_ context.Context, subject string) (*domain.ObfuscationResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.obfuscated = subject
	return &domain.ObfuscationResult{SubjectUUID: subject, Registered: true, RegisteredAt: time.Now()}, nil
}

func newTestRouter(svc Service) http.Handler {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewRouter(RouterDeps{
		Keys:         NewKeyStore([]string{testAPIKey}, []string{testObfuscateKey}),
		Versions:     NewVersionsHandler(svc, 3, 180, logger),
		Ping:         func(context.Context) error { return nil },
		MaxBodyBytes: 1 << 20,
		Logger:       logger,
	})
}

func validVersion(id string, seq int64) map[string]any {
	return map[string]any{
		"version_id":  id,
		"object_type": testInvoice,
		"object_uuid": testObjectUUID,
		"written_at":  "2026-12-03T12:34:56.789Z",
		"write_seq":   seq,
		"user":        map[string]string{"uuid": testSubject, "name": "Оператор"},
		"source":      "client",
		"write_mode":  "post",
		"hash":        strings.Repeat("a", 64),
		"subjects":    []string{strings.ToUpper(testSubject)},
		"header":      map[string]any{"Номер": "16880", "Проведен": true},
		"tables":      map[string]any{"Товары": []any{map[string]any{"LineNumber": 1, "Количество": seq}}},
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

func objectPath(objectType, objectUUID string) string {
	return "/api/v1/objects/" + url.PathEscape(objectType) + "/" + objectUUID
}

func ingest(t *testing.T, h http.Handler, versions ...any) ingestResponse {
	t.Helper()
	rec := do(t, h, http.MethodPost, "/api/v1/versions", testAPIKey, map[string]any{"versions": versions})
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
	var resp ingestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestScopes(t *testing.T) {
	base := objectPath(testInvoice, testObjectUUID)
	tests := []struct {
		method, path string
		key          string
		want         int
	}{
		{http.MethodPost, "/api/v1/versions", "", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/versions", "wrong", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/versions", testObfuscateKey, http.StatusForbidden},
		{http.MethodGet, base + "/versions", testObfuscateKey, http.StatusForbidden},
		{http.MethodGet, base + "/versions/" + versionOne, testObfuscateKey, http.StatusForbidden},
		{http.MethodGet, base + "/diff?from=" + versionOne + "&to=" + versionOne, testObfuscateKey, http.StatusForbidden},
		{http.MethodGet, "/api/v1/stats", testObfuscateKey, http.StatusForbidden},
		{http.MethodPost, "/api/v1/subjects/" + testSubject + "/obfuscate", testAPIKey, http.StatusForbidden},
		{http.MethodPost, "/api/v1/subjects/" + testSubject + "/obfuscate", "", http.StatusUnauthorized},
		{http.MethodGet, base + "/versions", testAPIKey, http.StatusOK},
		{http.MethodGet, "/api/v1/stats", testAPIKey, http.StatusOK},
		{http.MethodPost, "/api/v1/subjects/" + testSubject + "/obfuscate", testObfuscateKey, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path+" "+tt.key, func(t *testing.T) {
			rec := do(t, newTestRouter(&fakeService{}), tt.method, tt.path, tt.key, nil)
			if rec.Code != tt.want {
				t.Fatalf("got %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

func TestIngest(t *testing.T) {
	tests := []struct {
		name         string
		body         any
		svcErr       error
		wantCode     int
		wantAccepted int
		wantRejected []int
		wantErrCode  string
	}{
		{
			name:         "valid and invalid",
			body:         map[string]any{"versions": []any{validVersion(versionOne, 1), validVersion("not-a-uuid", 0)}},
			wantCode:     http.StatusOK,
			wantAccepted: 1,
			wantRejected: []int{1},
		},
		{
			name: "old doc_type is rejected per version",
			body: map[string]any{"versions": []any{func() map[string]any {
				v := validVersion(versionOne, 1)
				delete(v, "object_type")
				v["doc_type"] = "РасходнаяНакладная"
				return v
			}()}},
			wantCode:     http.StatusOK,
			wantRejected: []int{0},
		},
		{
			name: "catalog with post",
			body: map[string]any{"versions": []any{func() map[string]any {
				v := validVersion(versionOne, 1)
				v["object_type"] = "Справочник.Товары"
				return v
			}()}},
			wantCode:     http.StatusOK,
			wantRejected: []int{0},
		},
		{
			name: "tombstone without body",
			body: map[string]any{"versions": []any{func() map[string]any {
				v := validVersion(versionOne, 5)
				delete(v, "header")
				delete(v, "tables")
				v["deleted"], v["write_mode"] = true, "delete"
				return v
			}()}},
			wantCode:     http.StatusOK,
			wantAccepted: 1,
		},
		{
			name:        "empty batch",
			body:        map[string]any{"versions": []any{}},
			wantCode:    http.StatusBadRequest,
			wantErrCode: "EMPTY_BATCH",
		},
		{
			name:        "batch over limit",
			body:        map[string]any{"versions": []any{1, 2, 3, 4}},
			wantCode:    http.StatusRequestEntityTooLarge,
			wantErrCode: "BATCH_TOO_LARGE",
		},
		{
			name:        "storage failure",
			body:        map[string]any{"versions": []any{validVersion(versionOne, 1)}},
			svcErr:      errors.New("mongo down"),
			wantCode:    http.StatusServiceUnavailable,
			wantErrCode: "STORAGE_UNAVAILABLE",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &fakeService{err: tt.svcErr}
			rec := do(t, newTestRouter(svc), http.MethodPost, "/api/v1/versions", testAPIKey, tt.body)
			if rec.Code != tt.wantCode {
				t.Fatalf("got %d, want %d: %s", rec.Code, tt.wantCode, rec.Body)
			}
			if tt.wantErrCode != "" {
				if !strings.Contains(rec.Body.String(), `"code":"`+tt.wantErrCode+`"`) {
					t.Fatalf("want code %s: %s", tt.wantErrCode, rec.Body)
				}
				return
			}
			var resp ingestResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if len(resp.Accepted) != tt.wantAccepted || len(resp.Rejected) != len(tt.wantRejected) {
				t.Fatalf("accepted %v rejected %+v", resp.Accepted, resp.Rejected)
			}
			for i, idx := range tt.wantRejected {
				if resp.Rejected[i].Index != idx {
					t.Fatalf("rejected %+v", resp.Rejected)
				}
			}
		})
	}
}

func TestIngestNormalisesSubjectsAndDropsObfuscatedFlag(t *testing.T) {
	svc := &fakeService{}
	v := validVersion(versionOne, 1)
	v["obfuscated"] = true
	ingest(t, newTestRouter(svc), v)
	if len(svc.inserted) != 1 || svc.inserted[0].Subjects[0] != testSubject || svc.inserted[0].Obfuscated {
		t.Fatalf("stored %+v", svc.inserted)
	}
}

func TestReadEndpoints(t *testing.T) {
	svc := &fakeService{}
	h := newTestRouter(svc)
	ingest(t, h, validVersion(versionOne, 1), validVersion(versionTwo, 2))
	base := objectPath(testInvoice, testObjectUUID)

	tests := []struct {
		name     string
		path     string
		want     int
		contains []string
	}{
		{"list", base + "/versions", http.StatusOK, []string{`"object_type":"Документ.РасходнаяНакладная"`, `"n":1`, versionTwo}},
		{"list other type is empty", objectPath("Справочник.Контрагенты", testObjectUUID) + "/versions", http.StatusOK, []string{`"versions":[]`}},
		{"list bad type", objectPath("РасходнаяНакладная", testObjectUUID) + "/versions", http.StatusBadRequest, []string{"INVALID_OBJECT"}},
		{"list bad uuid", objectPath(testInvoice, "x") + "/versions", http.StatusBadRequest, []string{"INVALID_OBJECT"}},
		{"get keeps order", base + "/versions/" + versionOne, http.StatusOK, []string{`"header":{"Номер":"16880","Проведен":true}`}},
		{"get missing", base + "/versions/00000000-0000-0000-0000-000000000000", http.StatusNotFound, []string{"VERSION_NOT_FOUND"}},
		{"diff", base + "/diff?from=" + versionOne + "&to=" + versionTwo, http.StatusOK, []string{`"header":[]`, `"fields":[{"name":"Количество","change":"changed","from":1,"to":2}]`}},
		{"diff without to", base + "/diff?from=" + versionOne, http.StatusBadRequest, []string{"INVALID_QUERY"}},
		{"diff missing version", base + "/diff?from=" + versionOne + "&to=00000000-0000-0000-0000-000000000000", http.StatusNotFound, []string{"VERSION_NOT_FOUND", "to:"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodGet, tt.path, testAPIKey, nil)
			if rec.Code != tt.want {
				t.Fatalf("got %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
			for _, c := range tt.contains {
				if !strings.Contains(rec.Body.String(), c) {
					t.Errorf("missing %s in %s", c, rec.Body)
				}
			}
		})
	}
}

func TestStatsDays(t *testing.T) {
	tests := []struct {
		query    string
		want     int
		wantDays int
	}{
		{"", http.StatusOK, 30},
		{"?days=7", http.StatusOK, 7},
		{"?days=180", http.StatusOK, 180},
		{"?days=181", http.StatusBadRequest, 0},
		{"?days=0", http.StatusBadRequest, 0},
		{"?days=x", http.StatusBadRequest, 0},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			svc := &fakeService{}
			rec := do(t, newTestRouter(svc), http.MethodGet, "/api/v1/stats"+tt.query, testAPIKey, nil)
			if rec.Code != tt.want || svc.statsDays != tt.wantDays {
				t.Fatalf("got %d days %d: %s", rec.Code, svc.statsDays, rec.Body)
			}
		})
	}
}

func TestObfuscate(t *testing.T) {
	tests := []struct {
		name    string
		subject string
		svcErr  error
		want    int
		wantArg string
	}{
		{"ok, uuid lowercased", strings.ToUpper(testSubject), nil, http.StatusOK, testSubject},
		{"bad uuid", "x", nil, http.StatusBadRequest, ""},
		{"storage failure", testSubject, errors.New("down"), http.StatusServiceUnavailable, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &fakeService{err: tt.svcErr}
			rec := do(t, newTestRouter(svc), http.MethodPost, "/api/v1/subjects/"+tt.subject+"/obfuscate", testObfuscateKey, nil)
			if rec.Code != tt.want || svc.obfuscated != tt.wantArg {
				t.Fatalf("got %d arg %q: %s", rec.Code, svc.obfuscated, rec.Body)
			}
		})
	}
}
