package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	testVersionID = "ce0615db-721e-46ff-816d-1a819c78d709"
	testObjectID  = "8c99a689-05e0-49c4-bdc2-fe16c99a0532"
	testSubject   = "9ceee8a3-7eb0-44c4-90a0-019d2fba5577"
)

func versionJSON(t *testing.T, patch map[string]any) []byte {
	t.Helper()
	v := map[string]any{
		"version_id":  testVersionID,
		"object_type": "Документ.РасходнаяНакладная",
		"object_uuid": testObjectID,
		"written_at":  "2026-12-03T12:34:56.789Z",
		"write_seq":   1,
		"user":        map[string]string{"uuid": testSubject, "name": "Оператор"},
		"source":      "client",
		"write_mode":  "post",
		"hash":        strings.Repeat("a", 64),
		"header":      map[string]any{"Номер": "16880"},
		"tables":      map[string]any{},
	}
	for k, val := range patch {
		if val == nil {
			delete(v, k)
			continue
		}
		v[k] = val
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		patch   map[string]any
		raw     string
		wantErr []string
	}{
		{name: "document", patch: nil},
		{name: "catalog write", patch: map[string]any{"object_type": "Справочник.Контрагенты", "write_mode": "write"}},
		{name: "catalog delete tombstone", patch: map[string]any{"object_type": "Справочник.Товары", "write_mode": "delete", "deleted": true, "header": nil, "tables": nil}},
		{name: "catalog cannot post", patch: map[string]any{"object_type": "Справочник.Товары", "write_mode": "post"}, wantErr: []string{"write_mode"}},
		{name: "type without class", patch: map[string]any{"object_type": "РасходнаяНакладная"}, wantErr: []string{"object_type"}},
		{name: "unknown class", patch: map[string]any{"object_type": "Регистр.Цены"}, wantErr: []string{"object_type"}},
		{name: "empty name", patch: map[string]any{"object_type": "Документ."}, wantErr: []string{"object_type"}},
		{name: "old field names", patch: map[string]any{"object_type": nil, "object_uuid": nil, "doc_type": "РасходнаяНакладная"}, wantErr: []string{"object_type", "object_uuid"}},
		{name: "header not an object", patch: map[string]any{"header": []any{1}}, wantErr: []string{"header"}},
		{name: "missing tables", patch: map[string]any{"tables": nil}, wantErr: []string{"tables"}},
		{name: "created", patch: map[string]any{"created": true}},
		{name: "tombstone not created", patch: map[string]any{"write_mode": "delete", "deleted": true, "created": false, "header": nil, "tables": nil}},
		{name: "tombstone cannot be created", patch: map[string]any{"write_mode": "delete", "deleted": true, "created": true, "header": nil, "tables": nil}, wantErr: []string{"created"}},
		{name: "bad subject", patch: map[string]any{"subjects": []string{"x"}}, wantErr: []string{"subjects"}},
		{name: "several errors", patch: map[string]any{"version_id": "x", "write_seq": 0, "hash": "ABC"}, wantErr: []string{"version_id", "write_seq", "hash"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var v Version
			if err := json.Unmarshal(versionJSON(t, tt.patch), &v); err != nil {
				t.Fatal(err)
			}
			err := v.Validate()
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want errors on %v, got none", tt.wantErr)
			}
			for _, field := range tt.wantErr {
				if !strings.Contains(err.Error(), field+":") {
					t.Errorf("error %q does not name %s", err, field)
				}
			}
		})
	}
}

func TestBodyRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "order kept", in: `{"Я":1,"А":2,"М":{"б":true,"а":null}}`, want: `{"Я":1,"А":2,"М":{"б":true,"а":null}}`},
		{name: "numbers", in: `{"i":818,"f":100.01,"neg":-2,"z":0}`, want: `{"i":818,"f":100.01,"neg":-2,"z":0}`},
		{name: "html not escaped", in: `{"s":"ТОВ \"Ромашка\" <b>&"}`, want: `{"s":"ТОВ \"Ромашка\" <b>&"}`},
		{name: "empty", in: `{}`, want: `{}`},
		{name: "rows", in: `{"Товары":[{"LineNumber":1},{"LineNumber":2}],"Оплата":[]}`, want: `{"Товары":[{"LineNumber":1},{"LineNumber":2}],"Оплата":[]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := ParseBody([]byte(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			out, err := b.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tt.want {
				t.Fatalf("got %s, want %s", out, tt.want)
			}
		})
	}
}

func TestParseBodyRejects(t *testing.T) {
	for _, in := range []string{`[]`, `"x"`, `1`, `{"a":1} {}`, `{"a":}`} {
		if _, err := ParseBody([]byte(in)); err == nil {
			t.Errorf("%s: want error", in)
		}
	}
}

func parseVersion(t *testing.T, objectType, header, tables string) *Version {
	t.Helper()
	v := &Version{ObjectType: objectType}
	if header != "" {
		h, err := ParseBody([]byte(header))
		if err != nil {
			t.Fatal(err)
		}
		v.Header = &h
	}
	if tables != "" {
		tb, err := ParseBody([]byte(tables))
		if err != nil {
			t.Fatal(err)
		}
		v.Tables = &tb
	}
	return v
}

func TestMaskerApply(t *testing.T) {
	rules := map[string]MaskRule{
		"Документ.РасходнаяНакладная": {
			Header: []string{"Контрагент", "Получил", "Пусто", "Сумма"},
			Tables: map[string][]string{"ДополнительнаяИнформация": {"Значение"}},
		},
		"Справочник.Контрагенты": {
			Header: []string{"Наименование"},
			Tables: map[string][]string{"ДополнительныеТелефоны": {AllColumns}},
		},
	}
	m := NewMasker("***", rules)

	tests := []struct {
		name       string
		objectType string
		header     string
		tables     string
		wantRule   bool
		wantHeader string
		wantTables string
	}{
		{
			name:       "invoice",
			objectType: "Документ.РасходнаяНакладная",
			header:     `{"Номер":"1","Контрагент":{"type":"Справочник.Контрагенты","uuid":"u","presentation":"Иванов"},"Получил":"Иванов И.","Пусто":"","Сумма":10,"Склад":null}`,
			tables:     `{"ДополнительнаяИнформация":[{"LineNumber":1,"Ключ":"phone","Значение":"+380"}],"Товары":[{"LineNumber":1,"Количество":2}]}`,
			wantRule:   true,
			wantHeader: `{"Номер":"1","Контрагент":{"type":"Справочник.Контрагенты","uuid":"u","presentation":"***"},"Получил":"***","Пусто":"","Сумма":"***","Склад":null}`,
			wantTables: `{"ДополнительнаяИнформация":[{"LineNumber":1,"Ключ":"phone","Значение":"***"}],"Товары":[{"LineNumber":1,"Количество":2}]}`,
		},
		{
			name:       "contractor card, all columns",
			objectType: "Справочник.Контрагенты",
			header:     `{"Код":"0001","Наименование":"Петрова"}`,
			tables:     `{"ДополнительныеТелефоны":[{"LineNumber":1,"Телефон":"+48","Примечание":"мама"}]}`,
			wantRule:   true,
			wantHeader: `{"Код":"0001","Наименование":"***"}`,
			wantTables: `{"ДополнительныеТелефоны":[{"LineNumber":1,"Телефон":"***","Примечание":"***"}]}`,
		},
		{
			name:       "null presentation stays",
			objectType: "Документ.РасходнаяНакладная",
			header:     `{"Контрагент":{"type":"Справочник.Контрагенты","uuid":"u","presentation":null}}`,
			tables:     `{}`,
			wantRule:   true,
			wantHeader: `{"Контрагент":{"type":"Справочник.Контрагенты","uuid":"u","presentation":null}}`,
			wantTables: `{}`,
		},
		{
			name:       "no rule for goods",
			objectType: "Справочник.Товары",
			header:     `{"Наименование":"Гель"}`,
			tables:     `{}`,
			wantRule:   false,
			wantHeader: `{"Наименование":"Гель"}`,
			wantTables: `{}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := parseVersion(t, tt.objectType, tt.header, tt.tables)
			if got := m.Apply(v); got != tt.wantRule {
				t.Fatalf("Apply = %v, want %v", got, tt.wantRule)
			}
			if v.Obfuscated != tt.wantRule {
				t.Fatalf("Obfuscated = %v", v.Obfuscated)
			}
			h, _ := json.Marshal(v.Header)
			tb, _ := json.Marshal(v.Tables)
			if string(h) != tt.wantHeader {
				t.Errorf("header\ngot  %s\nwant %s", h, tt.wantHeader)
			}
			if string(tb) != tt.wantTables {
				t.Errorf("tables\ngot  %s\nwant %s", tb, tt.wantTables)
			}
		})
	}
}

func TestMaskerTombstone(t *testing.T) {
	m := NewMasker("***", map[string]MaskRule{"Документ.РасходнаяНакладная": {Header: []string{"Получил"}}})
	v := &Version{ObjectType: "Документ.РасходнаяНакладная", Deleted: true}
	if !m.Apply(v) || v.Header != nil {
		t.Fatalf("tombstone: %+v", v)
	}
}

func TestDiff(t *testing.T) {
	ref := func(uuid, presentation string) string {
		return `{"type":"Справочник.Товары","uuid":"` + uuid + `","presentation":"` + presentation + `"}`
	}
	row := func(line int, uuid string, qty int) string {
		return `{"LineNumber":` + itoa(line) + `,"Товар":` + ref(uuid, "т"+uuid) + `,"Количество":` + itoa(qty) + `}`
	}

	tests := []struct {
		name       string
		fromHeader string
		toHeader   string
		fromTables string
		toTables   string
		wantHeader string
		wantTables string
	}{
		{
			name:       "identical",
			fromHeader: `{"Номер":"1"}`, toHeader: `{"Номер":"1"}`,
			fromTables: `{}`, toTables: `{}`,
			wantHeader: `[]`, wantTables: `[]`,
		},
		{
			name:       "header changed, added, removed; null kept",
			fromHeader: `{"Номер":"1","Проведен":false,"Старый":null,"Склад":null}`,
			toHeader:   `{"Номер":"1","Проведен":true,"Новый":5,"Склад":` + ref("s", "Склад") + `}`,
			fromTables: `{}`, toTables: `{}`,
			wantHeader: `[{"name":"Проведен","change":"changed","from":false,"to":true},{"name":"Новый","change":"added","to":5},{"name":"Склад","change":"changed","from":null,"to":{"type":"Справочник.Товары","uuid":"s","presentation":"Склад"}},{"name":"Старый","change":"removed","from":null}]`,
			wantTables: `[]`,
		},
		{
			name:       "presentation change is not a change; int vs float equal",
			fromHeader: `{"Контрагент":` + ref("c", "Иванов") + `,"Сумма":100}`,
			toHeader:   `{"Контрагент":` + ref("c", "***") + `,"Сумма":100.0}`,
			fromTables: `{}`, toTables: `{}`,
			wantHeader: `[]`, wantTables: `[]`,
		},
		{
			name:       "row inserted in the middle",
			fromHeader: `{}`, toHeader: `{}`,
			fromTables: `{"Товары":[` + row(1, "a", 1) + `,` + row(2, "b", 2) + `,` + row(3, "c", 3) + `]}`,
			toTables:   `{"Товары":[` + row(1, "a", 1) + `,` + row(2, "x", 9) + `,` + row(3, "b", 2) + `,` + row(4, "c", 3) + `]}`,
			wantHeader: `[]`,
			wantTables: `[{"name":"Товары","change":"changed","rows":[{"change":"added","to_line":2,"row":` + row(2, "x", 9) + `}],"unchanged":3}]`,
		},
		{
			name:       "row changed and row removed",
			fromHeader: `{}`, toHeader: `{}`,
			fromTables: `{"Товары":[` + row(1, "a", 1) + `,` + row(2, "b", 2) + `,` + row(3, "c", 3) + `]}`,
			toTables:   `{"Товары":[` + row(1, "a", 5) + `,` + row(2, "c", 3) + `]}`,
			wantHeader: `[]`,
			wantTables: `[{"name":"Товары","change":"changed","rows":[{"change":"changed","from_line":1,"to_line":1,"fields":[{"name":"Количество","change":"changed","from":1,"to":5}]},{"change":"removed","from_line":2,"row":` + row(2, "b", 2) + `}],"unchanged":1}]`,
		},
		{
			name:       "table added and removed",
			fromHeader: `{}`, toHeader: `{}`,
			fromTables: `{"Тара":[{"LineNumber":1,"Вес":2}]}`,
			toTables:   `{"Оплата":[{"LineNumber":1,"Сумма":10}]}`,
			wantHeader: `[]`,
			wantTables: `[{"name":"Оплата","change":"added","rows":[{"change":"added","to_line":1,"row":{"LineNumber":1,"Сумма":10}}],"unchanged":0},{"name":"Тара","change":"removed","rows":[{"change":"removed","from_line":1,"row":{"LineNumber":1,"Вес":2}}],"unchanged":0}]`,
		},
		{
			name:       "tombstone against snapshot",
			fromHeader: `{"Номер":"1"}`, toHeader: "",
			fromTables: `{}`, toTables: "",
			wantHeader: `[{"name":"Номер","change":"removed","from":"1"}]`,
			wantTables: `[]`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			from := parseVersion(t, "Документ.РасходнаяНакладная", tt.fromHeader, tt.fromTables)
			to := parseVersion(t, "Документ.РасходнаяНакладная", tt.toHeader, tt.toTables)
			d := Diff(from, to)
			h, _ := json.Marshal(d.Header)
			tb, _ := json.Marshal(d.Tables)
			if string(h) != tt.wantHeader {
				t.Errorf("header\ngot  %s\nwant %s", h, tt.wantHeader)
			}
			if string(tb) != tt.wantTables {
				t.Errorf("tables\ngot  %s\nwant %s", tb, tt.wantTables)
			}
		})
	}
}

func TestDiffLargeTablePairsByPosition(t *testing.T) {
	var from, to []string
	for i := 1; i <= 2100; i++ {
		from = append(from, `{"LineNumber":`+itoa(i)+`,"К":`+itoa(i)+`}`)
		to = append(to, `{"LineNumber":`+itoa(i)+`,"К":`+itoa(-i)+`}`)
	}
	f := parseVersion(t, "Документ.РасходнаяНакладная", `{}`, `{"Товары":[`+strings.Join(from, ",")+`]}`)
	g := parseVersion(t, "Документ.РасходнаяНакладная", `{}`, `{"Товары":[`+strings.Join(to, ",")+`]}`)
	d := Diff(f, g)
	if len(d.Tables) != 1 || len(d.Tables[0].Rows) != 2100 || d.Tables[0].Rows[0].Change != ChangeChanged {
		t.Fatalf("unexpected diff: %d tables", len(d.Tables))
	}
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func TestTitler(t *testing.T) {
	titler := NewTitler(map[string][]string{
		"Документ.РасходнаяНакладная": {"Номер", "Дата"},
		"Справочник.Контрагенты":      {"Код", "Наименование", "Контрагент"},
	})
	tests := []struct {
		name, objectType, header, want string
	}{
		{"number and date in rule order", "Документ.РасходнаяНакладная", `{"Дата":"2026-12-03T10:00:00","Проведен":true,"Номер":" 16880 "}`, "16880 2026-12-03T10:00:00"},
		{"missing and empty values skipped", "Документ.РасходнаяНакладная", `{"Номер":"","Сумма":1}`, ""},
		{"number and reference", "Справочник.Контрагенты", `{"Код":123,"Наименование":null,"Контрагент":{"type":"Справочник.Контрагенты","uuid":"x","presentation":"ТОВ Ромашка"}}`, "123 ТОВ Ромашка"},
		{"no rule", "Справочник.Товары", `{"Код":"1"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := parseVersion(t, tt.objectType, tt.header, `{}`)
			if got := titler.Title(v); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
	if got := titler.Title(&Version{ObjectType: "Документ.РасходнаяНакладная", Deleted: true}); got != "" {
		t.Fatalf("tombstone: %q", got)
	}
}

func TestMaskTitle(t *testing.T) {
	m := NewMasker("***", map[string]MaskRule{"Справочник.Контрагенты": {Header: []string{"Наименование"}}})
	tests := []struct {
		name, objectType, title string
		attrs                   []string
		want                    string
	}{
		{"masked attribute", "Справочник.Контрагенты", "1 Іваненко", []string{"Код", "Наименование"}, "***"},
		{"no masked attribute", "Справочник.Контрагенты", "1", []string{"Код"}, "1"},
		{"no rule", "Справочник.Товары", "1 Гель", []string{"Код", "Наименование"}, "1 Гель"},
		{"empty title", "Справочник.Контрагенты", "", []string{"Наименование"}, ""},
	}
	for _, tt := range tests {
		v := &Version{ObjectType: tt.objectType, Title: tt.title}
		m.MaskTitle(v, tt.attrs)
		if v.Title != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, v.Title, tt.want)
		}
	}
}

func TestSearchCursor(t *testing.T) {
	c := SearchCursor{WrittenAt: time.Date(2026, 12, 3, 12, 34, 56, 789e6, time.UTC), VersionID: "ce0615db-721e-46ff-816d-1a819c78d709"}
	got, err := ParseSearchCursor(c.String())
	if err != nil || *got != c {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for _, bad := range []string{"", "!!", "MTIz", "eF9jZTA2MTVkYg"} {
		if _, err := ParseSearchCursor(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
