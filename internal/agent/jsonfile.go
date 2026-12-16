package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// decodeSettings reads a settings file of one level (DeviceFile) into v, a
// pointer to a struct of json-tagged fields. Stricter than encoding/json,
// so a typo never reads as a default: besides checkJSONKeys' refusals, an
// unknown key (keys match exactly, where encoding/json ignores case) and a
// value of the wrong type are errors naming the key. An empty file is an
// error too: `{}` is a file with no settings.
func decodeSettings(data []byte, v any) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("empty: write {} for a file without settings")
	}
	if err := checkJSONKeys(data); err != nil {
		return err
	}
	obj, err := jsonObject(data)
	if err != nil {
		return err
	}
	fields := jsonFields(reflect.TypeOf(v).Elem())
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		if _, ok := fields[key]; !ok {
			return fmt.Errorf("unknown key %q", key)
		}
	}
	if err := json.Unmarshal(data, v); err != nil {
		return settingsError(err)
	}
	return nil
}

// jsonFields are the indexes of struct t's fields by json key.
func jsonFields(t reflect.Type) map[string]int {
	fields := map[string]int{}
	for i := range t.NumField() {
		if name := jsonName(t.Field(i)); name != "" && name != "-" {
			fields[name] = i
		}
	}
	return fields
}

// checkJSONKeys checks that data is one JSON object and nothing after it,
// with no key given twice (encoding/json keeps the last silently) and no
// null (it reads one as the default), at any depth.
func checkJSONKeys(data []byte) error {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return errors.New("want a JSON object ({...})")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // a number too big for a float64 is its key's to refuse
	if err := checkJSONValue(dec, "", false); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON: more after the object")
	}
	return nil
}

// checkJSONValue is checkJSONKeys of dec's next value, the one at key path
// path, or an element of the list there.
func checkJSONValue(dec *json.Decoder, path string, inList bool) error {
	tok, err := dec.Token()
	if err != nil {
		return settingsError(err)
	}
	switch tok {
	case nil:
		if inList {
			return fmt.Errorf("key %q: null in a list", path)
		}
		return fmt.Errorf("key %q: null: leave the key out for the default", path)
	case json.Delim('['):
		for dec.More() {
			if err := checkJSONValue(dec, path, true); err != nil {
				return err
			}
		}
	case json.Delim('{'):
		keys := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return settingsError(err)
			}
			key, _ := tok.(string) // a key is always a string
			at := joinKey(path, key)
			if keys[key] {
				return fmt.Errorf("key %q given twice", at)
			}
			keys[key] = true
			if err := checkJSONValue(dec, at, false); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	if _, err := dec.Token(); err != nil { // the closing bracket
		return settingsError(err)
	}
	return nil
}

// settingsError says what encoding/json found, in the file's terms: the
// key, the value's type, where the JSON broke.
func settingsError(err error) error {
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("invalid JSON at byte %d: %s", syntax.Offset, strings.TrimPrefix(syntax.Error(), "json: "))
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("invalid JSON: it ends too early")
	case errors.As(err, &typ):
		return fmt.Errorf("key %q: want %s, not %s", typ.Field, jsonKind(typ.Type.Kind().String()), typ.Value)
	}
	return errors.New(strings.TrimPrefix(err.Error(), "json: "))
}

// jsonKind names a Go kind as JSON calls it.
func jsonKind(kind string) string {
	switch {
	case kind == "bool":
		return "true or false"
	case kind == "string":
		return "a string"
	case kind == "slice", kind == "array":
		return "a list"
	case kind == "struct", kind == "map":
		return "an object"
	case strings.HasPrefix(kind, "int"), strings.HasPrefix(kind, "uint"):
		return "a whole number"
	case strings.HasPrefix(kind, "float"):
		return "a number"
	}
	return kind
}
