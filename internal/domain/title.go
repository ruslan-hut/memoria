package domain

import (
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/bson"
)

// Titler builds the title of a version — the short text a person finds an
// object by, such as the number and date of a document or the code and name
// of a catalog item — from header attributes listed per object type in the
// rules file.
type Titler struct {
	attrs map[string][]string
}

// NewTitler builds a titler; attrs are keyed by object_type.
func NewTitler(attrs map[string][]string) *Titler {
	return &Titler{attrs: attrs}
}

// Has reports whether the object type has a title rule.
func (t *Titler) Has(objectType string) bool {
	_, ok := t.attrs[objectType]
	return ok
}

// Types returns the object types that have a title rule.
func (t *Titler) Types() []string {
	out := make([]string, 0, len(t.attrs))
	for k := range t.attrs {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Attrs returns the title attributes of the object type.
func (t *Titler) Attrs(objectType string) []string {
	return t.attrs[objectType]
}

// Title joins the listed header attributes of v with spaces, skipping empty
// values. A reference gives its presentation. A version without a header or
// a rule has no title.
func (t *Titler) Title(v *Version) string {
	attrs, ok := t.attrs[v.ObjectType]
	if !ok || v.Header == nil {
		return ""
	}
	parts := make([]string, 0, len(attrs))
	for _, name := range attrs {
		for _, e := range *v.Header {
			if e.Key != name {
				continue
			}
			if s := titleValue(e.Value); s != "" {
				parts = append(parts, s)
			}
			break
		}
	}
	return strings.Join(parts, " ")
}

func titleValue(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case int32:
		return strconv.FormatInt(int64(t), 10)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bson.D:
		if _, _, ok := isRef(t); ok {
			for _, e := range t {
				if e.Key == "presentation" {
					s, _ := e.Value.(string)
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}
