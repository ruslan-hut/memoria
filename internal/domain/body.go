package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/bson"
)

// Body is a JSON object from 1C (header or tables) kept as an ordered BSON
// document: the service does not know the object structure and must not lose
// attribute order. Values are nil, bool, string, int64/int32, float64,
// bson.D and bson.A.
type Body bson.D

// ParseBody decodes a JSON object keeping key order. Integers become int64,
// other numbers float64.
func ParseBody(raw []byte) (Body, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("must be a JSON object")
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("must be a JSON object")
	}
	doc, err := decodeObject(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the object")
	}
	return Body(doc), nil
}

func decodeObject(dec *json.Decoder) (bson.D, error) {
	doc := bson.D{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("object key expected, got %v", tok)
		}
		v, err := decodeValue(dec)
		if err != nil {
			return nil, err
		}
		doc = append(doc, bson.E{Key: key, Value: v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return doc, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			return decodeObject(dec)
		case '[':
			arr := bson.A{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i, nil
		}
		f, err := t.Float64()
		if err != nil {
			return nil, fmt.Errorf("number %s: %w", t, err)
		}
		return f, nil
	default:
		return t, nil
	}
}

// UnmarshalJSON implements json.Unmarshaler.
func (b *Body) UnmarshalJSON(raw []byte) error {
	parsed, err := ParseBody(raw)
	if err != nil {
		return err
	}
	*b = parsed
	return nil
}

// MarshalJSON writes the object with its original key order.
func (b Body) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	if err := writeJSON(&buf, bson.D(b)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Value wraps one body value for JSON output; a nil *Value is omitted, a
// Value holding nil is written as null.
type Value struct {
	V any
}

// MarshalJSON implements json.Marshaler.
func (v Value) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	if err := writeJSON(&buf, v.V); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeJSON(buf *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bson.D:
		buf.WriteByte('{')
		for i, e := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeScalar(buf, e.Key); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := writeJSON(buf, e.Value); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case Body:
		return writeJSON(buf, bson.D(t))
	case bson.A:
		return writeArray(buf, t)
	case []any:
		return writeArray(buf, t)
	default:
		return writeScalar(buf, t)
	}
	return nil
}

func writeArray(buf *bytes.Buffer, arr []any) error {
	buf.WriteByte('[')
	for i, e := range arr {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := writeJSON(buf, e); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeScalar(buf *bytes.Buffer, v any) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	// Encode appends a newline
	buf.Truncate(buf.Len() - 1)
	return nil
}

// isRef reports whether a value is a 1C reference {type, uuid, presentation}.
func isRef(d bson.D) (typ, uuid string, ok bool) {
	var hasType, hasUUID bool
	for _, e := range d {
		switch e.Key {
		case "type":
			typ, hasType = e.Value.(string)
		case "uuid":
			uuid, hasUUID = e.Value.(string)
		}
	}
	return typ, uuid, hasType && hasUUID
}

// canonical renders a value for comparison: references by type and uuid only
// (presentations are taken at export time and may be masked), numbers by
// value, object keys sorted.
func canonical(v any) string {
	var sb strings.Builder
	writeCanonical(&sb, v)
	return sb.String()
}

func writeCanonical(sb *strings.Builder, v any) {
	switch t := v.(type) {
	case nil:
		sb.WriteString("null")
	case bool:
		sb.WriteString(strconv.FormatBool(t))
	case string:
		sb.WriteString(strconv.Quote(t))
	case int32:
		sb.WriteString(strconv.FormatFloat(float64(t), 'g', -1, 64))
	case int64:
		if t > 1<<53 || t < -(1<<53) {
			sb.WriteString(strconv.FormatInt(t, 10))
			return
		}
		sb.WriteString(strconv.FormatFloat(float64(t), 'g', -1, 64))
	case float64:
		sb.WriteString(strconv.FormatFloat(t, 'g', -1, 64))
	case Body:
		writeCanonical(sb, bson.D(t))
	case bson.D:
		if typ, uuid, ok := isRef(t); ok {
			sb.WriteString("ref(" + strconv.Quote(typ) + "," + strconv.Quote(uuid) + ")")
			return
		}
		keys := make([]int, len(t))
		for i := range t {
			keys[i] = i
		}
		sort.SliceStable(keys, func(a, b int) bool { return t[keys[a]].Key < t[keys[b]].Key })
		sb.WriteByte('{')
		for n, i := range keys {
			if n > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(strconv.Quote(t[i].Key))
			sb.WriteByte(':')
			writeCanonical(sb, t[i].Value)
		}
		sb.WriteByte('}')
	case bson.A:
		writeCanonicalArray(sb, t)
	case []any:
		writeCanonicalArray(sb, t)
	default:
		fmt.Fprintf(sb, "%T:%v", t, t)
	}
}

func writeCanonicalArray(sb *strings.Builder, arr []any) {
	sb.WriteByte('[')
	for i, e := range arr {
		if i > 0 {
			sb.WriteByte(',')
		}
		writeCanonical(sb, e)
	}
	sb.WriteByte(']')
}
