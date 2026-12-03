package domain

import (
	"go.mongodb.org/mongo-driver/bson"
)

// Change kinds in a diff.
const (
	ChangeAdded   = "added"
	ChangeRemoved = "removed"
	ChangeChanged = "changed"
)

// lcsLimit caps the LCS table of one tabular section (rows × rows after the
// common prefix and suffix are cut). Beyond it rows are paired by position.
const lcsLimit = 4_000_000

// VersionDiff compares two versions of one object.
type VersionDiff struct {
	ObjectType string         `json:"object_type"`
	ObjectUUID string         `json:"object_uuid"`
	From       VersionSummary `json:"from"`
	To         VersionSummary `json:"to"`
	Header     []FieldChange  `json:"header"`
	Tables     []TableChange  `json:"tables"`
}

// FieldChange is one changed header attribute or row cell. From is absent
// for added fields, To for removed ones.
type FieldChange struct {
	Name   string `json:"name"`
	Change string `json:"change"`
	From   *Value `json:"from,omitempty"`
	To     *Value `json:"to,omitempty"`
}

// TableChange lists changed rows of one tabular section; unchanged rows are
// only counted.
type TableChange struct {
	Name      string      `json:"name"`
	Change    string      `json:"change"`
	Rows      []RowChange `json:"rows"`
	Unchanged int         `json:"unchanged"`
}

// RowChange is one added, removed or changed row. Lines are LineNumber of the
// row in the from and to versions.
type RowChange struct {
	Change   string        `json:"change"`
	FromLine int64         `json:"from_line,omitempty"`
	ToLine   int64         `json:"to_line,omitempty"`
	Fields   []FieldChange `json:"fields,omitempty"`
	Row      *Value        `json:"row,omitempty"`
}

// Diff compares two versions: header by attribute, tabular sections by row.
// References are compared by type and uuid, so a renamed or masked
// presentation is not a change. Fields missing in one version (the object
// structure changed in the Configurator) are reported as added or removed.
func Diff(from, to *Version) *VersionDiff {
	d := &VersionDiff{
		ObjectType: to.ObjectType,
		ObjectUUID: to.ObjectUUID,
		From:       from.Summary(),
		To:         to.Summary(),
		Header:     diffFields(bodyDoc(from.Header), bodyDoc(to.Header), ""),
		Tables:     []TableChange{},
	}

	fromTables, toTables := bodyDoc(from.Tables), bodyDoc(to.Tables)
	for _, t := range toTables {
		toRows, _ := asArray(t.Value)
		fromValue, ok := lookup(fromTables, t.Key)
		if !ok {
			d.Tables = append(d.Tables, wholeTable(t.Key, ChangeAdded, toRows))
			continue
		}
		fromRows, _ := asArray(fromValue)
		if tc, changed := diffRows(t.Key, fromRows, toRows); changed {
			d.Tables = append(d.Tables, tc)
		}
	}
	for _, f := range fromTables {
		if _, ok := lookup(toTables, f.Key); !ok {
			fromRows, _ := asArray(f.Value)
			d.Tables = append(d.Tables, wholeTable(f.Key, ChangeRemoved, fromRows))
		}
	}

	return d
}

func bodyDoc(b *Body) bson.D {
	if b == nil {
		return nil
	}
	return bson.D(*b)
}

func lookup(d bson.D, key string) (any, bool) {
	for _, e := range d {
		if e.Key == key {
			return e.Value, true
		}
	}
	return nil, false
}

// diffFields compares two objects key by key in the order of the to version;
// removed keys follow. skip names a key to ignore (LineNumber in rows).
func diffFields(from, to bson.D, skip string) []FieldChange {
	changes := []FieldChange{}
	for _, e := range to {
		if e.Key == skip {
			continue
		}
		old, ok := lookup(from, e.Key)
		switch {
		case !ok:
			changes = append(changes, FieldChange{Name: e.Key, Change: ChangeAdded, To: &Value{e.Value}})
		case canonical(old) != canonical(e.Value):
			changes = append(changes, FieldChange{Name: e.Key, Change: ChangeChanged, From: &Value{old}, To: &Value{e.Value}})
		}
	}
	for _, e := range from {
		if e.Key == skip {
			continue
		}
		if _, ok := lookup(to, e.Key); !ok {
			changes = append(changes, FieldChange{Name: e.Key, Change: ChangeRemoved, From: &Value{e.Value}})
		}
	}
	return changes
}

func wholeTable(name, change string, rows []any) TableChange {
	tc := TableChange{Name: name, Change: change, Rows: []RowChange{}}
	for i, r := range rows {
		rc := RowChange{Change: change, Row: &Value{r}}
		if change == ChangeAdded {
			rc.ToLine = lineNumber(r, i)
		} else {
			rc.FromLine = lineNumber(r, i)
		}
		tc.Rows = append(tc.Rows, rc)
	}
	return tc
}

// diffRows aligns rows by content (LCS on rows without LineNumber), so an
// inserted row does not turn every following row into a change. Unmatched
// rows between two aligned ones are paired by position as changed; the rest
// are added or removed.
func diffRows(name string, from, to []any) (TableChange, bool) {
	tc := TableChange{Name: name, Change: ChangeChanged, Rows: []RowChange{}}

	fromKeys, toKeys := rowKeys(from), rowKeys(to)
	pairs := align(fromKeys, toKeys)

	fi, ti := 0, 0
	emitGap := func(fEnd, tEnd int) {
		for fi < fEnd && ti < tEnd {
			tc.Rows = append(tc.Rows, RowChange{
				Change:   ChangeChanged,
				FromLine: lineNumber(from[fi], fi),
				ToLine:   lineNumber(to[ti], ti),
				Fields:   diffFields(rowDoc(from[fi]), rowDoc(to[ti]), lineNumberKey),
			})
			fi++
			ti++
		}
		for ; fi < fEnd; fi++ {
			tc.Rows = append(tc.Rows, RowChange{Change: ChangeRemoved, FromLine: lineNumber(from[fi], fi), Row: &Value{from[fi]}})
		}
		for ; ti < tEnd; ti++ {
			tc.Rows = append(tc.Rows, RowChange{Change: ChangeAdded, ToLine: lineNumber(to[ti], ti), Row: &Value{to[ti]}})
		}
	}

	for _, p := range pairs {
		emitGap(p[0], p[1])
		tc.Unchanged++
		fi, ti = p[0]+1, p[1]+1
	}
	emitGap(len(from), len(to))

	return tc, len(tc.Rows) > 0
}

func rowKeys(rows []any) []string {
	keys := make([]string, len(rows))
	for i, r := range rows {
		d := rowDoc(r)
		if d == nil {
			keys[i] = canonical(r)
			continue
		}
		without := make(bson.D, 0, len(d))
		for _, e := range d {
			if e.Key != lineNumberKey {
				without = append(without, e)
			}
		}
		keys[i] = canonical(without)
	}
	return keys
}

func rowDoc(r any) bson.D {
	d, _ := r.(bson.D)
	return d
}

func lineNumber(r any, index int) int64 {
	if v, ok := lookup(rowDoc(r), lineNumberKey); ok {
		switch n := v.(type) {
		case int64:
			return n
		case int32:
			return int64(n)
		case float64:
			return int64(n)
		}
	}
	return int64(index + 1)
}

// align returns index pairs of equal rows in order: common prefix and suffix
// first, LCS on the middle.
func align(a, b []string) [][2]int {
	var pairs [][2]int

	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		pairs = append(pairs, [2]int{start, start})
		start++
	}
	endA, endB := len(a), len(b)
	var suffix [][2]int
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
		suffix = append(suffix, [2]int{endA, endB})
	}

	n, m := endA-start, endB-start
	if n > 0 && m > 0 && n*m <= lcsLimit {
		pairs = append(pairs, lcs(a[start:endA], b[start:endB], start)...)
	}

	for i := len(suffix) - 1; i >= 0; i-- {
		pairs = append(pairs, suffix[i])
	}
	return pairs
}

func lcs(a, b []string, offset int) [][2]int {
	n, m := len(a), len(b)
	// table[i][j] = LCS length of a[i:] and b[j:]
	table := make([]int32, (n+1)*(m+1))
	at := func(i, j int) int32 { return table[i*(m+1)+j] }
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				table[i*(m+1)+j] = at(i+1, j+1) + 1
			case at(i+1, j) >= at(i, j+1):
				table[i*(m+1)+j] = at(i+1, j)
			default:
				table[i*(m+1)+j] = at(i, j+1)
			}
		}
	}

	var pairs [][2]int
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			pairs = append(pairs, [2]int{offset + i, offset + j})
			i++
			j++
		case at(i+1, j) >= at(i, j+1):
			i++
		default:
			j++
		}
	}
	return pairs
}
