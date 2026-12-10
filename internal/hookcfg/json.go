package hookcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type member struct {
	key   string
	value any
}

// object tracks member order separately from the JSON values.
type object []member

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
	*o = append(*o, member{key, value})
}

func (o *object) remove(i int) {
	copy((*o)[i:], (*o)[i+1:])
	(*o)[len(*o)-1] = member{}
	*o = (*o)[:len(*o)-1]
}

func (o *object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, field := range *o {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(field.key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(field.value)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func readValue(dec *json.Decoder) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		fields := object{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			value, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			fields = append(fields, member{key.(string), value})
		}
		_, err := dec.Token()
		return &fields, err
	case json.Delim('['):
		values := []any{}
		for dec.More() {
			value, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		_, err := dec.Token()
		return values, err
	default:
		return token, nil
	}
}

func parse(existing []byte) (root, hooks *object, err error) {
	if len(bytes.Trim(existing, " \t\n\r")) == 0 {
		return &object{}, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(existing))
	dec.UseNumber()
	value, err := readValue(dec)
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
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}
