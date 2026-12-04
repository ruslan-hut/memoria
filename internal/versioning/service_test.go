package versioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ruslan/memoria/internal/config"
	"github.com/ruslan/memoria/internal/domain"
	"github.com/ruslan/memoria/internal/mongotest"
	"github.com/ruslan/memoria/internal/repository/mongodb"
)

const (
	invoice     = "Документ.Накладная"
	cashOrder   = "Документ.КассовыйОрдер"
	contractor  = "Справочник.Контрагенты"
	goods       = "Справочник.Номенклатура"
	objectA     = "8c99a689-05e0-49c4-bdc2-fe16c99a0532"
	subjectA    = "9ceee8a3-7eb0-44c4-90a0-019d2fba5577"
	subjectB    = "11111111-1111-4111-8111-111111111111"
	personal    = "Іваненко Марія"
	maskedValue = "***"
)

func vid(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

type fixture struct {
	svc      *Service
	versions *mongodb.VersionRepository
	subjects *mongodb.SubjectRepository
}

// newFixture uses the generic rules fixture in internal/config/testdata.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := mongotest.Database(t)
	versions := mongodb.NewVersionRepository(db)
	if err := versions.EnsureIndexes(context.Background(), 180*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	rules, err := config.LoadRules("../config/testdata/obfuscation.yaml")
	if err != nil {
		t.Fatal(err)
	}
	subjects := mongodb.NewSubjectRepository(db)
	return &fixture{
		svc:      New(versions, subjects, domain.NewMasker(maskedValue, rules.Mask), domain.NewTitler(rules.Titles), slog.New(slog.NewTextHandler(io.Discard, nil))),
		versions: versions,
		subjects: subjects,
	}
}

func snapshot(t *testing.T, n int, objectType string, seq int64, subjects ...string) domain.Version {
	t.Helper()
	ref := `{"type":"Справочник.Контрагенты","uuid":"` + subjectA + `","presentation":"` + personal + `"}`
	var header, tables string
	switch objectType {
	case invoice:
		header = `{"Номер":"16880","Контрагент":` + ref + `,"Получатель":"` + personal + `","АдресДоставки":"Київ, вул. Хрещатик 1","СуммаДокумента":100}`
		tables = `{"ДополнительнаяИнформация":[{"LineNumber":1,"Ключ":"phone","Значение":"+380501234567"}],"Товары":[{"LineNumber":1,"Количество":2}]}`
	case cashOrder:
		header = `{"Номер":"7","Контрагент":` + ref + `,"Сумма":50}`
		tables = `{"РасшифровкаПлатежа":[{"LineNumber":1,"Плательщик":"` + personal + `","IBAN":"UA213223130000026007233566001","Сумма":50}]}`
	case contractor:
		header = `{"Код":"000123","Наименование":"Квітка","ПолноеНаименование":"` + personal + `","Телефон":"+380501234567","НеАктивный":false}`
		tables = `{"КонтактнаяИнформация":[{"LineNumber":1,"Телефон":"+48500000000","Примечание":"` + personal + `"}]}`
	case goods:
		header = `{"Код":"1","Наименование":"Гель-лак ` + personal + `"}`
		tables = `{}`
	}
	h, err := domain.ParseBody([]byte(header))
	if err != nil {
		t.Fatal(err)
	}
	tb, err := domain.ParseBody([]byte(tables))
	if err != nil {
		t.Fatal(err)
	}
	return domain.Version{
		VersionID:  vid(n),
		ObjectType: objectType,
		ObjectUUID: objectA,
		WrittenAt:  time.Now().UTC(),
		WriteSeq:   seq,
		User:       domain.User{UUID: subjectB, Name: "Оператор"},
		Source:     "client",
		WriteMode:  "write",
		Hash:       strings.Repeat("a", 64),
		Subjects:   subjects,
		Header:     &h,
		Tables:     &tb,
		ReceivedAt: time.Now().UTC(),
	}
}

func (f *fixture) stored(t *testing.T, objectType string, n int) (*domain.Version, string) {
	t.Helper()
	v, err := f.svc.Get(context.Background(), objectType, objectA, vid(n))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return v, string(b)
}

func TestObfuscateMasksStoredVersionsByType(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	batch := []domain.Version{
		snapshot(t, 1, invoice, 1, subjectA),
		snapshot(t, 2, cashOrder, 1, subjectA),
		snapshot(t, 3, contractor, 1, subjectA),
		snapshot(t, 4, goods, 1, subjectA), // no rule: counted, kept
		snapshot(t, 5, invoice, 2, subjectB),
		snapshot(t, 6, invoice, 3), // общий контрагент: no subjects
	}
	if _, err := f.svc.Ingest(ctx, batch); err != nil {
		t.Fatal(err)
	}

	res, err := f.svc.Obfuscate(ctx, subjectA)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Registered || res.Found != 4 || res.Masked != 3 || res.WithoutRule != 1 {
		t.Fatalf("result %+v", res)
	}

	tests := []struct {
		name       string
		objectType string
		n          int
		masked     bool
		mustKeep   []string
	}{
		{"invoice", invoice, 1, true, []string{`"uuid":"` + subjectA + `"`, `"Ключ":"phone"`, `"СуммаДокумента":100`, `"Количество":2`}},
		{"cash order", cashOrder, 2, true, []string{`"uuid":"` + subjectA + `"`, `"Сумма":50`}},
		{"contractor card", contractor, 3, true, []string{`"Код":"000123"`, `"Наименование":"Квітка"`, `"НеАктивный":false`}},
		{"goods without rule", goods, 4, false, nil},
		{"other subject", invoice, 5, false, nil},
		{"no subject", invoice, 6, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, js := f.stored(t, tt.objectType, tt.n)
			if v.Obfuscated != tt.masked {
				t.Fatalf("obfuscated = %v", v.Obfuscated)
			}
			leaks := []string{personal, "+380501234567", "+48500000000", "Хрещатик", "UA2132231300"}
			for _, l := range leaks {
				if tt.masked && strings.Contains(js, l) {
					t.Errorf("leaks %q: %s", l, js)
				}
			}
			if !tt.masked && !strings.Contains(js, personal) {
				t.Errorf("masked without reason: %s", js)
			}
			for _, k := range tt.mustKeep {
				if !strings.Contains(js, k) {
					t.Errorf("lost %s: %s", k, js)
				}
			}
		})
	}

	again, err := f.svc.Obfuscate(ctx, subjectA)
	if err != nil || again.Registered || !again.RegisteredAt.Equal(res.RegisteredAt) || again.Masked != 3 {
		t.Fatalf("repeat call: %+v %v", again, err)
	}
}

func TestIngestMasksRegisteredSubjects(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.svc.Obfuscate(ctx, subjectA); err != nil {
		t.Fatal(err)
	}

	batch := []domain.Version{
		snapshot(t, 1, invoice, 1, subjectA),
		snapshot(t, 2, contractor, 1, subjectA, subjectB),
		snapshot(t, 3, invoice, 2, subjectB),
	}
	stored, err := f.svc.Ingest(ctx, batch)
	if err != nil || len(stored) != 3 {
		t.Fatalf("ingest: %v %v", stored, err)
	}

	for _, c := range []struct {
		objectType string
		n          int
		masked     bool
	}{{invoice, 1, true}, {contractor, 2, true}, {invoice, 3, false}} {
		v, js := f.stored(t, c.objectType, c.n)
		if v.Obfuscated != c.masked || strings.Contains(js, personal) == c.masked {
			t.Errorf("%s #%d: obfuscated %v: %s", c.objectType, c.n, v.Obfuscated, js)
		}
	}
}

// A version stored before its subject was registered, then resent (1C did
// not get the answer): the duplicate is not rewritten by insert, so the
// second pass of Ingest must mask the stored copy.
func TestResentVersionOfRegisteredSubjectIsMasked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	v := snapshot(t, 1, invoice, 1, subjectA)
	// stored directly, as if the obfuscation sweep ran just before this insert
	if _, err := f.versions.InsertMany(ctx, []domain.Version{v}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.subjects.Register(ctx, subjectA, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Ingest(ctx, []domain.Version{snapshot(t, 1, invoice, 1, subjectA)}); err != nil {
		t.Fatal(err)
	}
	got, js := f.stored(t, invoice, 1)
	if !got.Obfuscated || strings.Contains(js, personal) {
		t.Fatalf("resent version not masked: %s", js)
	}
}

func TestDiffThroughService(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	v1 := snapshot(t, 1, invoice, 1)
	v2 := snapshot(t, 2, invoice, 2)
	h, _ := domain.ParseBody([]byte(`{"Номер":"16880","Контрагент":{"type":"Справочник.Контрагенты","uuid":"` + subjectA + `","presentation":"Нова назва"},"Получатель":"Петренко","АдресДоставки":"Київ, вул. Хрещатик 1","СуммаДокумента":120}`))
	v2.Header = &h
	if _, err := f.svc.Ingest(ctx, []domain.Version{v1, v2}); err != nil {
		t.Fatal(err)
	}

	d, err := f.svc.Diff(ctx, invoice, objectA, vid(1), vid(2))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(d.Header)
	want := `[{"name":"Получатель","change":"changed","from":"` + personal + `","to":"Петренко"},{"name":"СуммаДокумента","change":"changed","from":100,"to":120}]`
	if string(got) != want {
		t.Fatalf("header diff\ngot  %s\nwant %s", got, want)
	}
	if len(d.Tables) != 0 || d.From.VersionID != vid(1) || d.To.WriteSeq != 2 {
		t.Fatalf("diff %+v", d)
	}

	if _, err := f.svc.Diff(ctx, invoice, objectA, vid(1), vid(9)); !errors.Is(err, domain.ErrVersionNotFound) {
		t.Fatalf("missing to: %v", err)
	}
	if _, err := f.svc.Diff(ctx, contractor, objectA, vid(1), vid(2)); !errors.Is(err, domain.ErrVersionNotFound) {
		t.Fatalf("other type: %v", err)
	}
}

func TestStatsWindow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.now = func() time.Time { return time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC) }

	inWindow := snapshot(t, 1, invoice, 1)
	inWindow.WrittenAt = time.Date(2026, 12, 2, 23, 59, 0, 0, time.UTC)
	outside := snapshot(t, 2, invoice, 2)
	outside.WrittenAt = time.Date(2026, 12, 1, 23, 59, 0, 0, time.UTC)
	if _, err := f.svc.Ingest(ctx, []domain.Version{inWindow, outside}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Obfuscate(ctx, subjectB); err != nil {
		t.Fatal(err)
	}

	st, err := f.svc.Stats(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Since.Equal(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) || st.Days != 2 {
		t.Fatalf("window %v %d", st.Since, st.Days)
	}
	if len(st.Daily) != 1 || st.Daily[0].Date != "2026-12-02" || st.Storage.Versions != 2 || st.Storage.Subjects != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func tombstone(n int, objectType, objectUUID string, seq int64, subjects ...string) domain.Version {
	return domain.Version{
		VersionID:  vid(n),
		ObjectType: objectType,
		ObjectUUID: objectUUID,
		WrittenAt:  time.Now().UTC(),
		WriteSeq:   seq,
		User:       domain.User{UUID: subjectB, Name: "Оператор"},
		Source:     "client",
		WriteMode:  "delete",
		Hash:       strings.Repeat("b", 64),
		Deleted:    true,
		Subjects:   subjects,
		ReceivedAt: time.Now().UTC(),
	}
}

func (f *fixture) title(t *testing.T, objectType, objectUUID string, n int) string {
	t.Helper()
	v, err := f.svc.Get(context.Background(), objectType, objectUUID, vid(n))
	if err != nil {
		t.Fatal(err)
	}
	return v.Title
}

func TestTitlesOnIngestAndObfuscation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const objectB = "22222222-2222-4222-8222-222222222222"
	const objectC = "33333333-3333-4333-8333-333333333333"

	order := snapshot(t, 3, cashOrder, 1, subjectA)
	order.ObjectUUID = objectB
	lone := tombstone(5, invoice, objectC, 7)
	lone.Title = "sent by 1C"

	// the tombstone of the invoice finds its previous version in the batch
	if _, err := f.svc.Ingest(ctx, []domain.Version{
		tombstone(2, invoice, objectA, 2), snapshot(t, 1, invoice, 1), order, lone,
		snapshot(t, 6, contractor, 1),
	}); err != nil {
		t.Fatal(err)
	}
	// the tombstone of the cash order finds it in storage; 1C sends no
	// subjects with it, so it inherits them with the title
	if _, err := f.svc.Ingest(ctx, []domain.Version{tombstone(4, cashOrder, objectB, 2)}); err != nil {
		t.Fatal(err)
	}
	if v, err := f.svc.Get(ctx, cashOrder, objectB, vid(4)); err != nil || !slices.Equal(v.Subjects, []string{subjectA}) {
		t.Fatalf("tombstone subjects: %+v %v", v, err)
	}

	tests := []struct {
		objectType, objectUUID string
		n                      int
		want                   string
	}{
		{invoice, objectA, 1, "16880"},
		{invoice, objectA, 2, "16880"},
		{cashOrder, objectB, 3, "7 " + personal},
		{cashOrder, objectB, 4, "7 " + personal},
		{invoice, objectC, 5, ""},
		{contractor, objectA, 6, "000123 Квітка"},
	}
	for _, tt := range tests {
		if got := f.title(t, tt.objectType, tt.objectUUID, tt.n); got != tt.want {
			t.Errorf("version %d: title %q, want %q", tt.n, got, tt.want)
		}
	}

	if _, err := f.svc.Obfuscate(ctx, subjectA); err != nil {
		t.Fatal(err)
	}
	if got := f.title(t, cashOrder, objectB, 3); got != "7 "+maskedValue {
		t.Errorf("masked version title %q", got)
	}
	if got := f.title(t, cashOrder, objectB, 4); got != maskedValue {
		t.Errorf("masked tombstone title %q", got)
	}

	// a registered subject: the title is masked before insert
	next := snapshot(t, 7, cashOrder, 3, subjectA)
	next.ObjectUUID = objectB
	if _, err := f.svc.Ingest(ctx, []domain.Version{next}); err != nil {
		t.Fatal(err)
	}
	if got := f.title(t, cashOrder, objectB, 7); got != "7 "+maskedValue {
		t.Errorf("ingested title %q", got)
	}

	// a registered subject, the previous version in the same batch
	const objectD = "44444444-4444-4444-8444-444444444444"
	order2 := snapshot(t, 8, cashOrder, 1, subjectA)
	order2.ObjectUUID = objectD
	if _, err := f.svc.Ingest(ctx, []domain.Version{order2, tombstone(9, cashOrder, objectD, 2)}); err != nil {
		t.Fatal(err)
	}
	if got := f.title(t, cashOrder, objectD, 9); got != maskedValue {
		t.Errorf("tombstone after masked version in batch: %q", got)
	}
}

func TestFillTitles(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const objectB = "22222222-2222-4222-8222-222222222222"

	order := snapshot(t, 3, cashOrder, 1, subjectA)
	order.ObjectUUID = objectB
	// stored before titles existed, the cash order masked by the old code
	if _, err := f.versions.InsertMany(ctx, []domain.Version{
		snapshot(t, 1, invoice, 1), tombstone(2, invoice, objectA, 2), order, tombstone(4, cashOrder, objectB, 2),
	}); err != nil {
		t.Fatal(err)
	}
	masker := domain.NewMasker(maskedValue, map[string]domain.MaskRule{cashOrder: {Header: []string{"Контрагент"}}})
	if _, err := f.versions.Mask(ctx, domain.MaskQuery{Subjects: []string{subjectA}}, masker.Apply); err != nil {
		t.Fatal(err)
	}

	if err := f.svc.FillTitles(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		objectType, objectUUID string
		n                      int
		want                   string
	}{
		{invoice, objectA, 1, "16880"},
		{invoice, objectA, 2, "16880"},
		{cashOrder, objectB, 3, "7 " + maskedValue},
		{cashOrder, objectB, 4, maskedValue},
	} {
		if got := f.title(t, c.objectType, c.objectUUID, c.n); got != c.want {
			t.Errorf("version %d: title %q, want %q", c.n, got, c.want)
		}
	}

	applied, err := f.versions.AppliedTitleRules(ctx)
	if err != nil || !slices.Equal(applied[invoice], []string{"Номер", "Дата"}) || len(applied) != 4 {
		t.Fatalf("applied rules %v %v", applied, err)
	}

	// a changed rule retitles only its type
	f.svc.titler = domain.NewTitler(map[string][]string{invoice: {"СуммаДокумента", "Номер"}, cashOrder: {"Номер", "Контрагент"}})
	if err := f.svc.FillTitles(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.title(t, invoice, objectA, 2); got != "100 16880" {
		t.Errorf("retitled tombstone %q", got)
	}
	if v, _ := f.svc.Get(ctx, cashOrder, objectB, vid(4)); !slices.Equal(v.Subjects, []string{subjectA}) {
		t.Errorf("tombstone did not inherit subjects: %v", v.Subjects)
	}

	// a removed rule clears its titles
	f.svc.titler = domain.NewTitler(map[string][]string{invoice: {"СуммаДокумента", "Номер"}})
	if err := f.svc.FillTitles(ctx); err != nil {
		t.Fatal(err)
	}
	if a, b := f.title(t, cashOrder, objectB, 3), f.title(t, cashOrder, objectB, 4); a != "" || b != "" {
		t.Errorf("titles of a removed rule: %q %q", a, b)
	}
	if applied, _ := f.versions.AppliedTitleRules(ctx); len(applied) != 1 {
		t.Errorf("applied rules %v", applied)
	}
}

func TestCreatedFlag(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	yes, no := true, false

	first := snapshot(t, 1, goods, 1)
	first.Created = &yes
	edit := snapshot(t, 2, goods, 2)
	edit.Created = &no
	unknown := snapshot(t, 3, goods, 3)
	if _, err := f.svc.Ingest(ctx, []domain.Version{first, edit, unknown}); err != nil {
		t.Fatal(err)
	}

	want := map[string]*bool{vid(1): &yes, vid(2): &no, vid(3): nil}
	same := func(a, b *bool) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

	list, err := f.svc.List(ctx, goods, first.ObjectUUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("list has %d versions, want 3", len(list))
	}
	for _, s := range list {
		if !same(s.Created, want[s.VersionID]) {
			t.Errorf("list %s: created %v, want %v", s.VersionID, s.Created, want[s.VersionID])
		}
	}

	page, err := f.svc.Search(ctx, domain.SearchQuery{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Versions) != 3 {
		t.Fatalf("search found %d versions, want 3", len(page.Versions))
	}
	for _, r := range page.Versions {
		if !same(r.Created, want[r.VersionID]) {
			t.Errorf("search %s: created %v, want %v", r.VersionID, r.Created, want[r.VersionID])
		}
	}

	got, err := f.svc.Get(ctx, goods, first.ObjectUUID, vid(1))
	if err != nil {
		t.Fatal(err)
	}
	if !same(got.Created, &yes) {
		t.Errorf("get: created %v, want true", got.Created)
	}
}

func TestSearch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const objectB = "22222222-2222-4222-8222-222222222222"
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	var batch []domain.Version
	for i := 1; i <= 5; i++ {
		v := snapshot(t, i, invoice, int64(i))
		v.WrittenAt = base.Add(time.Duration(i) * time.Minute)
		batch = append(batch, v)
	}
	// same written_at: the cursor must not lose or repeat one of them
	c := snapshot(t, 6, contractor, 1, subjectA)
	c.WrittenAt = base.Add(5 * time.Minute)
	c.User = domain.User{UUID: subjectA, Name: "Інший"}
	c.Source = "exchange_load"
	d := tombstone(7, contractor, objectA, 2, subjectA)
	d.WrittenAt = base.Add(6 * time.Minute)
	old := snapshot(t, 8, goods, 1)
	old.ObjectUUID = objectB
	old.WrittenAt = base.Add(-24 * time.Hour)
	batch = append(batch, c, d, old)
	if _, err := f.svc.Ingest(ctx, batch); err != nil {
		t.Fatal(err)
	}

	day := domain.SearchQuery{From: base.Truncate(24 * time.Hour), To: base.Truncate(24 * time.Hour).AddDate(0, 0, 1), Limit: 100}
	with := func(mod func(*domain.SearchQuery)) domain.SearchQuery {
		q := day
		mod(&q)
		return q
	}
	tests := []struct {
		name string
		q    domain.SearchQuery
		want []int
	}{
		{"period, newest first", day, []int{7, 6, 5, 4, 3, 2, 1}},
		{"previous day", with(func(q *domain.SearchQuery) { q.From, q.To = q.From.AddDate(0, 0, -1), q.From }), []int{8}},
		{"type", with(func(q *domain.SearchQuery) { q.ObjectType = contractor }), []int{7, 6}},
		{"title, case-insensitive", with(func(q *domain.SearchQuery) { q.Title = "КВІТ" }), []int{7, 6}},
		{"title is literal", with(func(q *domain.SearchQuery) { q.Title = "000.23" }), nil},
		{"user", with(func(q *domain.SearchQuery) { q.UserUUID = subjectA }), []int{6}},
		{"write mode", with(func(q *domain.SearchQuery) { q.WriteMode = "delete" }), []int{7}},
		{"deleted only", with(func(q *domain.SearchQuery) { q.DeletedOnly = true }), []int{7}},
		{"subject", with(func(q *domain.SearchQuery) { q.Subject = subjectA }), []int{7, 6}},
		{"source", with(func(q *domain.SearchQuery) { q.Source = "exchange_load" }), []int{6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := f.svc.Search(ctx, tt.q)
			if err != nil {
				t.Fatal(err)
			}
			var got []int
			for _, r := range page.Versions {
				var n int
				fmt.Sscanf(r.VersionID[len(r.VersionID)-12:], "%d", &n)
				got = append(got, n)
			}
			if !slices.Equal(got, tt.want) || page.NextCursor != "" {
				t.Fatalf("got %v next %q, want %v", got, page.NextCursor, tt.want)
			}
		})
	}

	var got []string
	q := with(func(q *domain.SearchQuery) { q.Limit = 2 })
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("cursor does not advance")
		}
		page, err := f.svc.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Versions {
			got = append(got, r.VersionID)
		}
		if page.NextCursor == "" {
			break
		}
		if q.After, err = domain.ParseSearchCursor(page.NextCursor); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{vid(7), vid(6), vid(5), vid(4), vid(3), vid(2), vid(1)}
	if !slices.Equal(got, want) {
		t.Fatalf("pages\ngot  %v\nwant %v", got, want)
	}

	page, err := f.svc.Search(ctx, with(func(q *domain.SearchQuery) { q.ObjectType = contractor; q.Limit = 1 }))
	if err != nil || len(page.Versions) != 1 {
		t.Fatal(page, err)
	}
	if r := page.Versions[0]; r.Title != "000123 Квітка" || !r.Deleted || r.ObjectUUID != objectA {
		t.Fatalf("row %+v", r)
	}
}
