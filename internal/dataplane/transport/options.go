package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// OptionError is a transport's refusal of one key of its options object. Key is
// the option's own name, without transports.<name>.options.
type OptionError struct {
	Key string
	Err error
}

func (e *OptionError) Error() string { return fmt.Sprintf("option %q: %v", e.Key, e.Err) }
func (e *OptionError) Unwrap() error { return e.Err }

// DecodeOptions reads a transport's options into v, a pointer to a struct whose
// fields are pointers tagged json:"key", so a key left out stays nil. An unknown
// key or a null is refused: a typo must never read as the default.
func DecodeOptions(options json.RawMessage, v any) error {
	if len(bytes.TrimSpace(options)) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(options, &obj); err != nil || obj == nil {
		return errors.New("options: want a JSON object")
	}
	rv := reflect.ValueOf(v).Elem()
	fields := map[string]reflect.Value{}
	for i := range rv.NumField() {
		name, _, _ := strings.Cut(rv.Type().Field(i).Tag.Get("json"), ",")
		fields[name] = rv.Field(i)
	}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		f, ok := fields[key]
		if !ok {
			return &OptionError{key, errors.New("unknown option")}
		}
		raw := bytes.TrimSpace(obj[key])
		if bytes.Equal(raw, []byte("null")) {
			return &OptionError{key, errors.New("null: leave the key out for the default")}
		}
		p := reflect.New(f.Type().Elem())
		if err := json.Unmarshal(raw, p.Interface()); err != nil {
			return &OptionError{key, fmt.Errorf("want %s, not %s", jsonKind(f.Type().Elem()), raw)}
		}
		f.Set(p)
	}
	return nil
}

func jsonKind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Bool:
		return "true or false"
	case reflect.String:
		return "a string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a whole number"
	case reflect.Float32, reflect.Float64:
		return "a number"
	}
	return "a JSON value"
}
