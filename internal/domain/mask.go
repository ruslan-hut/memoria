package domain

import (
	"slices"

	"go.mongodb.org/mongo-driver/bson"
)

// AllColumns in a table rule masks every column of a row except LineNumber.
const AllColumns = "*"

const lineNumberKey = "LineNumber"

// MaskRule lists the attributes of one object type that hold personal data.
type MaskRule struct {
	// Header lists header attributes.
	Header []string `yaml:"header"`
	// Tables maps a tabular section to its columns; AllColumns masks the row.
	Tables map[string][]string `yaml:"tables"`
}

// MaskQuery selects versions to mask. Subjects is required: an empty query
// must never sweep the whole collection.
type MaskQuery struct {
	Subjects []string
	// VersionIDs narrows the query to versions just ingested.
	VersionIDs []string
	// OnlyUnmasked skips versions already marked obfuscated.
	OnlyUnmasked bool
}

// MaskResult counts versions touched by one masking pass.
type MaskResult struct {
	// Found is the number of versions of the subject.
	Found int `json:"versions_found"`
	// Masked is the number of versions masked by a rule.
	Masked int `json:"versions_masked"`
	// WithoutRule is the number of versions whose object type has no rule:
	// stored as they are, a sign that the config misses a rule.
	WithoutRule int `json:"versions_without_rule"`
}

// Masker replaces personal data in version bodies by the configured rules.
// References keep their type and uuid; only the presentation is masked.
type Masker struct {
	mask  string
	rules map[string]MaskRule
}

// NewMasker builds a masker; rules are keyed by object_type.
func NewMasker(mask string, rules map[string]MaskRule) *Masker {
	return &Masker{mask: mask, rules: rules}
}

// Apply masks v in place and marks it obfuscated. It reports false, leaving v
// untouched, when the object type has no rule.
func (m *Masker) Apply(v *Version) bool {
	rule, ok := m.rules[v.ObjectType]
	if !ok {
		return false
	}

	if v.Header != nil {
		for i := range *v.Header {
			e := &(*v.Header)[i]
			if slices.Contains(rule.Header, e.Key) {
				e.Value = m.maskValue(e.Value)
			}
		}
	}

	if v.Tables != nil {
		for i := range *v.Tables {
			table := &(*v.Tables)[i]
			columns, ok := rule.Tables[table.Key]
			if !ok {
				continue
			}
			rows, ok := asArray(table.Value)
			if !ok {
				continue
			}
			all := slices.Contains(columns, AllColumns)
			for _, row := range rows {
				cells, ok := row.(bson.D)
				if !ok {
					continue
				}
				for j := range cells {
					c := &cells[j]
					if c.Key == lineNumberKey {
						continue
					}
					if all || slices.Contains(columns, c.Key) {
						c.Value = m.maskValue(c.Value)
					}
				}
			}
		}
	}

	v.Obfuscated = true
	return true
}

// MaskTitle masks the whole title of v when the rule of its type masks any of
// the title attributes. It is for a tombstone, whose title came from the
// previous version and cannot be rebuilt from a header.
func (m *Masker) MaskTitle(v *Version, attrs []string) {
	rule, ok := m.rules[v.ObjectType]
	if !ok || v.Title == "" {
		return
	}
	for _, a := range attrs {
		if slices.Contains(rule.Header, a) {
			v.Title = m.mask
			return
		}
	}
}

func (m *Masker) maskValue(v any) any {
	switch t := v.(type) {
	case string:
		if t == "" {
			return t
		}
		return m.mask
	case int32, int64, float64:
		// a listed attribute typed as Число in 1C (ИНН, phone) is still PII
		return m.mask
	case bson.D:
		if _, _, ok := isRef(t); ok {
			for i := range t {
				if t[i].Key == "presentation" {
					if s, ok := t[i].Value.(string); ok && s != "" {
						t[i].Value = m.mask
					}
				}
			}
			return t
		}
		for i := range t {
			t[i].Value = m.maskValue(t[i].Value)
		}
		return t
	case bson.A:
		for i := range t {
			t[i] = m.maskValue(t[i])
		}
		return t
	default:
		return v
	}
}

func asArray(v any) ([]any, bool) {
	switch t := v.(type) {
	case bson.A:
		return t, true
	case []any:
		return t, true
	}
	return nil, false
}
