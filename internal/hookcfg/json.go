package hookcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Hook configs belong to the user (and to other tools): rewriting one must
// change only RepoLens entries. Values are kept as parsed; strings keep
// their exact spelling (escapes such as & or \/ included), numbers
// their digits, and members their order.

type member struct {
	key   string
	raw   string // key as written, quotes included; "" for new members
	value any
}

// object tracks member order separately from the JSON values.
type object []member

// rawString is a string read from the config: written back verbatim.
type rawString struct {
	value string
	raw   string // quotes included
}

// str reads a string value, parsed or new.
func str(v any) (string, bool) {
	switch s := v.(type) {
	case string:
		return s, true
	case rawString:
		return s.value, true
	}
	return "", false
}

func (o *object) index(key string) int {
	for i, field := range *o {
		if field.key == key {
			return i
		}
	}
	return -1
}

func (o *object) get(key string) any {
	if i := o.index(key); i >= 0 {
		return (*o)[i].value
	}
	return nil
}

func (o *object) set(key string, value any) {
	if i := o.index(key); i >= 0 {
		(*o)[i].value = value
		return
	}
	*o = append(*o, member{key: key, value: value})
}

func (o *object) remove(i int) {
	copy((*o)[i:], (*o)[i+1:])
	(*o)[len(*o)-1] = member{}
	*o = (*o)[:len(*o)-1]
}

// reader decodes tokens and keeps the raw text of strings.
type reader struct {
	dec  *json.Decoder
	data []byte
}

// token returns the next token and, for a string, its raw text.
func (r *reader) token() (json.Token, string, error) {
	before := r.dec.InputOffset()
	tok, err := r.dec.Token()
	if err != nil {
		return nil, "", err
	}
	raw := ""
	if _, ok := tok.(string); ok {
		raw = string(bytes.TrimLeft(r.data[before:r.dec.InputOffset()], " \t\r\n,:"))
	}
	return tok, raw, nil
}

func (r *reader) value() (any, error) {
	tok, raw, err := r.token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		fields := object{}
		for r.dec.More() {
			key, rawKey, err := r.token()
			if err != nil {
				return nil, err
			}
			value, err := r.value()
			if err != nil {
				return nil, err
			}
			fields = append(fields, member{key: key.(string), raw: rawKey, value: value})
		}
		_, err := r.dec.Token()
		return &fields, err
	case json.Delim('['):
		values := []any{}
		for r.dec.More() {
			value, err := r.value()
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		_, err := r.dec.Token()
		return values, err
	}
	if s, ok := tok.(string); ok {
		return rawString{value: s, raw: raw}, nil
	}
	return tok, nil
}

func parse(existing []byte) (root, hooks *object, err error) {
	if len(bytes.Trim(existing, " \t\n\r")) == 0 {
		return &object{}, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(existing))
	dec.UseNumber()
	r := &reader{dec: dec, data: existing}
	value, err := r.value()
	if err != nil {
		return nil, nil, fmt.Errorf("read hook config: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, nil, errors.New("unexpected content after hook config")
	}
	root, ok := value.(*object)
	if !ok {
		return nil, nil, errors.New("hook config must be an object")
	}
	if i := root.index("hooks"); i >= 0 {
		hooks, ok = (*root)[i].value.(*object)
		if !ok {
			return nil, nil, errors.New("hooks must be an object")
		}
	}
	return root, hooks, nil
}

func output(existing []byte, root *object, changed bool) ([]byte, bool, error) {
	if !changed {
		return existing, false, nil
	}
	var buf bytes.Buffer
	if err := encode(&buf, root, ""); err != nil {
		return nil, false, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), true, nil
}

// encode writes v indented by two spaces per level, like
// json.MarshalIndent, with parsed strings as written.
func encode(buf *bytes.Buffer, v any, indent string) error {
	inner := indent + "  "
	switch v := v.(type) {
	case *object:
		if len(*v) == 0 {
			buf.WriteString("{}")
			return nil
		}
		buf.WriteString("{\n")
		for i, field := range *v {
			if i > 0 {
				buf.WriteString(",\n")
			}
			buf.WriteString(inner)
			if field.raw != "" {
				buf.WriteString(field.raw)
			} else {
				buf.WriteString(quote(field.key))
			}
			buf.WriteString(": ")
			if err := encode(buf, field.value, inner); err != nil {
				return err
			}
		}
		buf.WriteString("\n" + indent + "}")
	case []any:
		if len(v) == 0 {
			buf.WriteString("[]")
			return nil
		}
		buf.WriteString("[\n")
		for i, item := range v {
			if i > 0 {
				buf.WriteString(",\n")
			}
			buf.WriteString(inner)
			if err := encode(buf, item, inner); err != nil {
				return err
			}
		}
		buf.WriteString("\n" + indent + "]")
	case rawString:
		buf.WriteString(v.raw)
	case string:
		buf.WriteString(quote(v))
	case json.Number:
		buf.WriteString(v.String())
	case int:
		buf.WriteString(strconv.Itoa(v))
	case bool:
		buf.WriteString(strconv.FormatBool(v))
	case nil:
		buf.WriteString("null")
	default:
		return fmt.Errorf("hookcfg: cannot encode %T", v)
	}
	return nil
}

// quote encodes a new string without HTML escaping (a command's && stays
// readable).
func quote(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
