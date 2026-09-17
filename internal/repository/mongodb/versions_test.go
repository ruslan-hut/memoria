package mongodb

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ruslan/memoria/internal/domain"
)

// The body goes JSON → bson.D → JSON without a database; order of attributes
// and table rows must survive, values must not change type.
func TestBodyRoundTripKeepsOrderAndValues(t *testing.T) {
	header := `{"Дата":"2026-07-16T10:00:00","Номер":"16880","Проведен":true,"СуммаСкидкиТоваров":12.5,"Контрагент":{"type":"Справочник.Контрагенты","uuid":"8c99a689-05e0-49c4-bdc2-fe16c99a0532","presentation":"ТОВ \"Ромашка\""},"Склад":null}`
	tables := `{"Товары":[{"LineNumber":1,"Количество":2,"ЦенаСНДС":100.01},{"LineNumber":2,"Количество":818,"ЦенаСНДС":0}],"Оплата":[]}`

	v := &domain.Version{VersionID: "ce0615db-721e-46ff-816d-1a819c78d709", Header: json.RawMessage(header), Tables: json.RawMessage(tables)}

	doc, err := toDoc(v)
	if err != nil {
		t.Fatal(err)
	}
	back, err := fromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}

	assertSameJSON(t, "header", header, string(back.Header))
	assertSameJSON(t, "tables", tables, string(back.Tables))

	keys := []string{`"Дата"`, `"Номер"`, `"Проведен"`, `"СуммаСкидкиТоваров"`, `"Контрагент"`, `"Склад"`}
	last := -1
	for _, k := range keys {
		i := strings.Index(string(back.Header), k)
		if i <= last {
			t.Fatalf("attribute order lost at %s: %s", k, back.Header)
		}
		last = i
	}
}

func TestTombstoneHasNoBody(t *testing.T) {
	doc, err := toDoc(&domain.Version{Deleted: true})
	if err != nil {
		t.Fatal(err)
	}
	back, err := fromDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	if back.Header != nil || back.Tables != nil {
		t.Fatalf("tombstone body: header %s tables %s", back.Header, back.Tables)
	}
}

func assertSameJSON(t *testing.T, name, want, got string) {
	t.Helper()
	var w, g any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("%s: invalid JSON back: %v: %s", name, err, got)
	}
	wb, _ := json.Marshal(w)
	gb, _ := json.Marshal(g)
	if string(wb) != string(gb) {
		t.Fatalf("%s changed:\nwant %s\ngot  %s", name, wb, gb)
	}
}
