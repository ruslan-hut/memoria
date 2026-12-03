package mongodb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/ruslan/memoria/internal/domain"
	"github.com/ruslan/memoria/internal/mongotest"
)

const (
	invoice    = "Документ.РасходнаяНакладная"
	contractor = "Справочник.Контрагенты"
	goods      = "Справочник.Товары"
	objectA    = "8c99a689-05e0-49c4-bdc2-fe16c99a0532"
	subjectA   = "9ceee8a3-7eb0-44c4-90a0-019d2fba5577"
)

func vid(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

func body(t *testing.T, raw string) *domain.Body {
	t.Helper()
	b, err := domain.ParseBody([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return &b
}

func newVersion(t *testing.T, n int, objectType string, seq int64, writtenAt time.Time) domain.Version {
	t.Helper()
	return domain.Version{
		VersionID:  vid(n),
		ObjectType: objectType,
		ObjectUUID: objectA,
		WrittenAt:  writtenAt,
		WriteSeq:   seq,
		User:       domain.User{UUID: subjectA, Name: "Оператор"},
		Source:     "client",
		WriteMode:  "write",
		Hash:       strings.Repeat("a", 64),
		Metrics:    domain.Metrics{CaptureMs: seq, SizeBytes: seq * 100, JSONBytes: seq * 1000},
		Header:     body(t, `{"Дата":"2026-12-03T10:00:00","Номер":"16880","Контрагент":{"type":"Справочник.Контрагенты","uuid":"`+subjectA+`","presentation":"ТОВ \"Ромашка\""},"Сумма":12.5,"Склад":null}`),
		Tables:     body(t, `{"Товары":[{"LineNumber":1,"Количество":2},{"LineNumber":2,"Количество":818}],"Оплата":[]}`),
		ReceivedAt: writtenAt,
	}
}

func newRepo(t *testing.T) (*VersionRepository, *SubjectRepository) {
	t.Helper()
	db := mongotest.Database(t)
	r := NewVersionRepository(db)
	if err := r.EnsureIndexes(context.Background(), 180*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	return r, NewSubjectRepository(db)
}

func TestInsertManyIdempotentAndOrdered(t *testing.T) {
	r, _ := newRepo(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	// out of order on purpose: the list must follow write_seq
	batch := []domain.Version{
		newVersion(t, 3, invoice, 30, now),
		newVersion(t, 1, invoice, 10, now),
		newVersion(t, 2, invoice, 20, now),
	}
	if _, err := r.InsertMany(ctx, batch); err != nil {
		t.Fatal(err)
	}

	resent := append([]domain.Version{newVersion(t, 4, invoice, 40, now)}, batch...)
	stored, err := r.InsertMany(ctx, resent)
	if err != nil {
		t.Fatalf("resend: %v", err)
	}
	if len(stored) != 4 {
		t.Fatalf("resend accepted %d, want 4", len(stored))
	}

	list, err := r.ListByObject(ctx, invoice, objectA)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("list has %d versions, want 4", len(list))
	}
	for i, s := range list {
		if s.N != i+1 || s.WriteSeq != int64((i+1)*10) {
			t.Fatalf("row %d: n %d seq %d", i, s.N, s.WriteSeq)
		}
	}

	other, err := r.ListByObject(ctx, contractor, objectA)
	if err != nil || len(other) != 0 {
		t.Fatalf("same uuid, other type: %v %v", other, err)
	}
}

func TestGetKeepsBodyOrderAndTypes(t *testing.T) {
	r, _ := newRepo(t)
	ctx := context.Background()
	v := newVersion(t, 1, invoice, 1, time.Now().UTC().Truncate(time.Millisecond))
	empty := newVersion(t, 2, goods, 1, v.WrittenAt)
	empty.Tables = body(t, `{}`)
	tomb := newVersion(t, 3, invoice, 2, v.WrittenAt)
	tomb.Deleted, tomb.WriteMode, tomb.Header, tomb.Tables = true, "delete", nil, nil

	if _, err := r.InsertMany(ctx, []domain.Version{v, empty, tomb}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, objectType, id string
		wantHeader           string
		wantTables           string
	}{
		{"snapshot", invoice, vid(1), string(must(v.Header.MarshalJSON())), string(must(v.Tables.MarshalJSON()))},
		{"empty tables kept", goods, vid(2), string(must(empty.Header.MarshalJSON())), `{}`},
		{"tombstone", invoice, vid(3), "null", "null"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := r.Get(ctx, tt.objectType, objectA, tt.id)
			if err != nil {
				t.Fatal(err)
			}
			h, _ := json.Marshal(got.Header)
			tb, _ := json.Marshal(got.Tables)
			if string(h) != tt.wantHeader || string(tb) != tt.wantTables {
				t.Fatalf("got\n%s\n%s\nwant\n%s\n%s", h, tb, tt.wantHeader, tt.wantTables)
			}
		})
	}

	if _, err := r.Get(ctx, contractor, objectA, vid(1)); err != domain.ErrVersionNotFound {
		t.Fatalf("other type: %v", err)
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func TestTTLIndexFollowsRetention(t *testing.T) {
	r, _ := newRepo(t)
	ctx := context.Background()

	for _, days := range []int{30, 30, 365} {
		if err := r.EnsureIndexes(ctx, time.Duration(days)*24*time.Hour); err != nil {
			t.Fatal(err)
		}
		got, found, err := r.ttlSeconds(ctx)
		if err != nil || !found || got != int32(days*86400) {
			t.Fatalf("retention %d: got %d found %v err %v", days, got, found, err)
		}
	}
}

func TestMaskWritesBodiesBack(t *testing.T) {
	r, _ := newRepo(t)
	ctx := context.Background()
	now := time.Now().UTC()

	withSubject := newVersion(t, 1, invoice, 1, now)
	withSubject.Subjects = []string{subjectA}
	noRule := newVersion(t, 2, goods, 1, now)
	noRule.Subjects = []string{subjectA}
	otherSubject := newVersion(t, 3, invoice, 2, now)
	otherSubject.Subjects = []string{"11111111-1111-4111-8111-111111111111"}
	if _, err := r.InsertMany(ctx, []domain.Version{withSubject, noRule, otherSubject}); err != nil {
		t.Fatal(err)
	}

	m := domain.NewMasker("***", map[string]domain.MaskRule{
		invoice: {Header: []string{"Контрагент"}, Tables: map[string][]string{"ДополнительнаяИнформация": {domain.AllColumns}}},
	})

	res, err := r.Mask(ctx, domain.MaskQuery{Subjects: []string{subjectA}}, m.Apply)
	if err != nil {
		t.Fatal(err)
	}
	if res != (domain.MaskResult{Found: 2, Masked: 1, WithoutRule: 1}) {
		t.Fatalf("result %+v", res)
	}

	got, err := r.Get(ctx, invoice, objectA, vid(1))
	if err != nil {
		t.Fatal(err)
	}
	h, _ := json.Marshal(got.Header)
	tb, _ := json.Marshal(got.Tables)
	if !got.Obfuscated || !strings.Contains(string(h), `"uuid":"`+subjectA+`","presentation":"***"`) || strings.Contains(string(h), "Ромашка") {
		t.Fatalf("header not masked: %s", h)
	}
	if string(tb) != `{"Товары":[{"LineNumber":1,"Количество":2},{"LineNumber":2,"Количество":818}],"Оплата":[]}` {
		t.Fatalf("tables without a rule must stay: %s", tb)
	}

	untouched, _ := r.Get(ctx, invoice, objectA, vid(3))
	if untouched.Obfuscated || !strings.Contains(string(must(json.Marshal(untouched.Header))), "Ромашка") {
		t.Fatal("version of another subject masked")
	}

	again, err := r.Mask(ctx, domain.MaskQuery{Subjects: []string{subjectA}, OnlyUnmasked: true}, m.Apply)
	if err != nil || again.Found != 1 {
		t.Fatalf("only unmasked: %+v %v", again, err)
	}

	if _, err := r.Mask(ctx, domain.MaskQuery{}, m.Apply); err == nil {
		t.Fatal("empty query must be refused")
	}
}

func TestStats(t *testing.T) {
	r, s := newRepo(t)
	ctx := context.Background()
	day1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	day2 := day1.Add(24 * time.Hour)

	var batch []domain.Version
	for i := 1; i <= 20; i++ {
		v := newVersion(t, i, invoice, int64(i), day1)
		if i > 10 {
			v.WrittenAt = day2
		}
		batch = append(batch, v)
	}
	contractorV := newVersion(t, 21, contractor, 7, day2)
	tomb := newVersion(t, 22, contractor, 1000, day2)
	tomb.Deleted, tomb.WriteMode, tomb.Header, tomb.Tables = true, "delete", nil, nil
	old := newVersion(t, 23, invoice, 5000, day1.AddDate(0, -1, 0))
	batch = append(batch, contractorV, tomb, old)
	if _, err := r.InsertMany(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Register(ctx, subjectA, day2); err != nil {
		t.Fatal(err)
	}

	st, err := r.Stats(ctx, day1.Truncate(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	wantDaily := []domain.DailyCount{
		{Date: "2026-12-01", ObjectType: invoice, Versions: 10},
		{Date: "2026-12-02", ObjectType: invoice, Versions: 10},
		{Date: "2026-12-02", ObjectType: contractor, Versions: 2},
	}
	if len(st.Daily) != len(wantDaily) {
		t.Fatalf("daily %+v", st.Daily)
	}
	for _, w := range wantDaily {
		found := false
		for _, g := range st.Daily {
			if g == w {
				found = true
			}
		}
		if !found {
			t.Errorf("daily misses %+v: %+v", w, st.Daily)
		}
	}

	byType := map[string]domain.TypeStats{}
	for _, ts := range st.ByType {
		byType[ts.ObjectType] = ts
	}
	inv := byType[invoice]
	if inv.Versions != 20 || inv.CaptureMs.Max != 20 || inv.SizeBytes.Max != 2000 || inv.CaptureMs.P50 < 9 || inv.CaptureMs.P50 > 11 || inv.CaptureMs.P95 < 18 {
		t.Errorf("invoice stats %+v", inv)
	}
	cs := byType[contractor]
	if cs.Versions != 2 || cs.Deleted != 1 || cs.CaptureMs.Max != 7 {
		t.Errorf("contractor stats must skip the tombstone: %+v", cs)
	}

	if st.Storage.Versions != 23 || st.Storage.DataBytes == 0 || st.Storage.IndexBytes == 0 {
		t.Errorf("storage %+v", st.Storage)
	}
}

func TestSubjectRegistry(t *testing.T) {
	_, s := newRepo(t)
	ctx := context.Background()
	first := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

	at, created, err := s.Register(ctx, subjectA, first)
	if err != nil || !created || !at.Equal(first) {
		t.Fatalf("first register: %v %v %v", at, created, err)
	}
	at, created, err = s.Register(ctx, subjectA, first.Add(time.Hour))
	if err != nil || created || !at.Equal(first) {
		t.Fatalf("second register keeps the first time: %v %v %v", at, created, err)
	}

	got, err := s.Registered(ctx, []string{subjectA, "11111111-1111-4111-8111-111111111111"})
	if err != nil || len(got) != 1 || !got[subjectA] {
		t.Fatalf("registered: %v %v", got, err)
	}
	if n, err := s.Count(ctx); err != nil || n != 1 {
		t.Fatalf("count %d %v", n, err)
	}
}

// bson.D nested in a stored body must come back as bson.D, or masking of
// references read from the database would silently do nothing.
func TestNestedDocumentsDecodeAsD(t *testing.T) {
	r, _ := newRepo(t)
	ctx := context.Background()
	v := newVersion(t, 1, invoice, 1, time.Now())
	if _, err := r.InsertMany(ctx, []domain.Version{v}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(ctx, invoice, objectA, vid(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range *got.Header {
		if e.Key == "Контрагент" {
			if _, ok := e.Value.(bson.D); !ok {
				t.Fatalf("reference decoded as %T", e.Value)
			}
		}
	}
	for _, e := range *got.Tables {
		if _, ok := e.Value.(bson.A); !ok {
			t.Fatalf("table %s decoded as %T", e.Key, e.Value)
		}
	}
}
