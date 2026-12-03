package versioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ruslan/memoria/internal/config"
	"github.com/ruslan/memoria/internal/domain"
	"github.com/ruslan/memoria/internal/mongotest"
	"github.com/ruslan/memoria/internal/repository/mongodb"
)

const (
	invoice     = "Документ.РасходнаяНакладная"
	cashOrder   = "Документ.КассовыйОрдер"
	contractor  = "Справочник.Контрагенты"
	goods       = "Справочник.Товары"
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

// newFixture uses the rules shipped in config/obfuscation.yaml, so the tests
// also check that the real rules mask the four object types.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := mongotest.Database(t)
	versions := mongodb.NewVersionRepository(db)
	if err := versions.EnsureIndexes(context.Background(), 180*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	rules, err := config.LoadRules("../../config/obfuscation.yaml")
	if err != nil {
		t.Fatal(err)
	}
	subjects := mongodb.NewSubjectRepository(db)
	return &fixture{
		svc:      New(versions, subjects, domain.NewMasker(maskedValue, rules), slog.New(slog.NewTextHandler(io.Discard, nil))),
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
		header = `{"Номер":"16880","Контрагент":` + ref + `,"Получил":"` + personal + `","ДоставкаАдрес":"Київ, вул. Хрещатик 1","СуммаВзаиморасчетов":100}`
		tables = `{"ДополнительнаяИнформация":[{"LineNumber":1,"Ключ":"phone","Значение":"+380501234567"}],"Товары":[{"LineNumber":1,"Количество":2}]}`
	case cashOrder:
		header = `{"Номер":"7","Аналитика":` + ref + `,"Сумма":50}`
		tables = `{"ДанныеНеРаспознаныхПлатежей":[{"LineNumber":1,"НаименованиеПлательщика":"` + personal + `","IBAN":"UA213223130000026007233566001","Сумма":50}]}`
	case contractor:
		header = `{"Код":"000123","Наименование":"` + personal + `","Телефон":"+380501234567","НеАктивный":false}`
		tables = `{"ДополнительныеТелефоны":[{"LineNumber":1,"Телефон":"+48500000000","Примечание":"` + personal + `"}],"Дубликаты":[]}`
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
		{"invoice", invoice, 1, true, []string{`"uuid":"` + subjectA + `"`, `"Ключ":"phone"`, `"СуммаВзаиморасчетов":100`, `"Количество":2`}},
		{"cash order", cashOrder, 2, true, []string{`"uuid":"` + subjectA + `"`, `"Сумма":50`}},
		{"contractor card", contractor, 3, true, []string{`"Код":"000123"`, `"НеАктивный":false`}},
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
	h, _ := domain.ParseBody([]byte(`{"Номер":"16880","Контрагент":{"type":"Справочник.Контрагенты","uuid":"` + subjectA + `","presentation":"Нова назва"},"Получил":"Петренко","ДоставкаАдрес":"Київ, вул. Хрещатик 1","СуммаВзаиморасчетов":120}`))
	v2.Header = &h
	if _, err := f.svc.Ingest(ctx, []domain.Version{v1, v2}); err != nil {
		t.Fatal(err)
	}

	d, err := f.svc.Diff(ctx, invoice, objectA, vid(1), vid(2))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(d.Header)
	want := `[{"name":"Получил","change":"changed","from":"` + personal + `","to":"Петренко"},{"name":"СуммаВзаиморасчетов","change":"changed","from":100,"to":120}]`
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
