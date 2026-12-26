package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type configKey struct {
	path  string // dns.upstream
	flag  string // the path in kebab-case
	field reflect.StructField
	def   string // as its flag's text; a transport's timings are its own
	index []int  // from FileConfig or the transport's entry, for reflect.Value.FieldByIndexErr
	// transport is the name whose entry the key is in, if it is in one.
	transport string
	// entry is the listed entry the key belongs to (transports.reality),
	// grant the list flag that lists it; both empty outside one.
	entry, grant string
}

type grantEntry struct {
	flag string // the list flag: transports, server.roles
	name string // reality, egress
	path string // transports.reality, server.egress
	// from FileConfig: the entry's pointer, or the map that name is a key of
	index []int
}

var (
	redialType     = reflect.TypeFor[Redial]()
	rawMessageType = reflect.TypeFor[json.RawMessage]()
	durationType   = reflect.TypeFor[time.Duration]()
)

var walkedConfig = sync.OnceValues(walkConfig)

func configKeys() []configKey { keys, _ := walkedConfig(); return keys }

func grantEntries() []grantEntry { _, entries := walkedConfig(); return entries }

func walkConfig() (keys []configKey, entries []grantEntry) {
	var walk func(t reflect.Type, at []int, prefix, entry, grant, transport string)
	walk = func(t reflect.Type, at []int, prefix, entry, grant, transport string) {
		for i := range t.NumField() {
			f := t.Field(i)
			name := jsonName(f)
			if name == "" || name == "-" || f.Tag.Get("flag") == "-" {
				continue
			}
			path, index := joinKey(prefix, name), append(slices.Clone(at), i)
			e, g := entry, grant
			if f.Type.Kind() == reflect.Map {
				for _, name := range transportNames() {
					ep, lg := joinKey(path, name), f.Tag.Get("grant")
					entries = append(entries, grantEntry{flag: lg, name: name, path: ep, index: index})
					walk(f.Type.Elem().Elem(), nil, ep, ep, lg, name)
				}
				continue
			}
			if lg, ok := f.Tag.Lookup("grant"); ok {
				e, g = path, lg
				entries = append(entries, grantEntry{flag: lg, name: name, path: path, index: index})
			}
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if !isSection(ft) || ft == redialType {
				def := f.Tag.Get("default")
				if _, given := f.Tag.Lookup("default"); !given {
					def = fmt.Sprint(reflect.ValueOf(newTransportConfig(transport)).Elem().FieldByIndex(index))
				}
				keys = append(keys, configKey{path: path, flag: flagName(path), field: f, def: def, index: index, entry: e, grant: g, transport: transport})
			}
			if isSection(ft) {
				walk(ft, index, path, e, g, transport)
			}
		}
	}
	walk(reflect.TypeFor[FileConfig](), nil, "", "", "", "")
	return keys, entries
}

func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name
}

func joinKey(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

func flagName(path string) string { return strings.ReplaceAll(path, "_", "-") }

// isSection: a struct is walked into.
func isSection(t reflect.Type) bool { return t.Kind() == reflect.Struct }

// defaultFileConfig lists no entry (no transport, no role).
func defaultFileConfig() FileConfig {
	var c FileConfig
	applyDefaults(reflect.ValueOf(&c).Elem(), "")
	return c
}

func applyDefaults(v reflect.Value, prefix string) {
	for i := range v.NumField() {
		f, fv := v.Type().Field(i), v.Field(i)
		name := jsonName(f)
		if name == "" || name == "-" {
			continue
		}
		path := joinKey(prefix, name)
		def := f.Tag.Get("default")
		switch {
		case f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Map:
			// Listed entries: nil until listed.
		case isSection(f.Type):
			applyDefaults(fv, path)
		case def == "" && f.Type.Kind() != reflect.Bool:
			// None, or the platform's: the zero value.
		default:
			if err := setText(fv, f, def); err != nil {
				panic(fmt.Sprintf("agent: config.json key %s: bad default %q: %v", path, def, err))
			}
		}
	}
}

// newEntry doesn't know its keys' paths: a bad default panics naming the
// entry's type.
func newEntry(t reflect.Type) reflect.Value {
	p := reflect.New(t.Elem())
	applyDefaults(p.Elem(), t.Elem().Name())
	return p
}

// setText sets a leaf from a flag's or a default's text: a list is
// comma-separated, an options object JSON.
func setText(fv reflect.Value, f reflect.StructField, text string) error {
	switch {
	case fv.Type() == rawMessageType:
		obj, err := optionsObject([]byte(text))
		if err != nil {
			return err
		}
		fv.SetBytes(obj)
		return nil
	case fv.Kind() == reflect.Slice:
		var items []string
		for item := range strings.SplitSeq(text, ",") {
			if item = strings.TrimSpace(item); item != "" {
				items = append(items, item)
			}
		}
		return setList(fv, f, items)
	case fv.Type() == durationType:
		lo, _ := time.ParseDuration(f.Tag.Get("min"))
		hi, _ := time.ParseDuration(f.Tag.Get("max"))
		d, err := time.ParseDuration(text)
		if err != nil || d < lo || d > hi {
			return fmt.Errorf("%q: want a duration from %v to %v", text, lo, hi)
		}
		fv.SetInt(int64(d))
	case fv.Kind() == reflect.Bool:
		switch text {
		case "true", "false":
			fv.SetBool(text == "true")
		default:
			return fmt.Errorf("%q: want true or false", text)
		}
	case fv.Kind() == reflect.Int:
		n, err := strconv.Atoi(text)
		lo, _ := strconv.Atoi(f.Tag.Get("min"))
		hi, _ := strconv.Atoi(f.Tag.Get("max"))
		if err != nil || n < lo || n > hi {
			return fmt.Errorf("%q: want a whole number from %d to %d", text, lo, hi)
		}
		fv.SetInt(int64(n))
	case fv.Kind() == reflect.String:
		if err := checkString(f, text); err != nil {
			return err
		}
		fv.SetString(text)
	default:
		panic("agent: config.json key " + f.Name + " of an unsupported type " + fv.Type().String())
	}
	return nil
}

func checkString(f reflect.StructField, s string) error {
	if enum, ok := f.Tag.Lookup("enum"); ok {
		values := strings.Split(enum, ",")
		if !slices.Contains(values, s) {
			return fmt.Errorf("%q: want %s", s, strings.Join(values, ", "))
		}
		return nil
	}
	switch check := f.Tag.Get("check"); check {
	case "interface":
		return checkInterfaceName(s)
	case "upstream":
		_, err := parseUpstream(s)
		return err
	case "prefix":
		_, err := parseEgressPrefix(s)
		return err
	case "rule":
		_, err := netmap.ParseRule(s)
		return err
	case "program":
		if !filepath.IsAbs(s) || filepath.Clean(s) != s {
			return fmt.Errorf("%q: want the program's absolute path", s)
		}
		return nil
	case "":
		return nil
	default:
		panic("agent: config.json key " + f.Name + ": unknown check " + check)
	}
}

func setList(fv reflect.Value, f reflect.StructField, items []string) error {
	if f.Tag.Get("check") == "rule" && len(items) > rules.MaxLocalRules {
		return fmt.Errorf("more than %d rules", rules.MaxLocalRules)
	}
	for _, item := range items {
		if err := checkString(f, item); err != nil {
			return err
		}
	}
	fv.Set(reflect.ValueOf(items))
	return nil
}

// optionsObject refuses a repeated key or a null at any depth: the plugin
// would never see either.
func optionsObject(b []byte) (json.RawMessage, error) {
	if err := checkJSONKeys(b); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return nil, settingsError(err)
	}
	return out.Bytes(), nil
}

func jsonObject(b []byte) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) || json.Unmarshal(b, &obj) != nil {
		return nil, errors.New("want a JSON object ({...})")
	}
	return obj, nil
}

func jsonKindOf(t reflect.Type) string {
	switch t {
	case rawMessageType:
		return "an object"
	case durationType:
		return "a string"
	}
	return jsonKind(t.Kind().String())
}

// setJSON sets a leaf from the file's raw value, which must be of the leaf's
// JSON kind: a string for a duration.
func setJSON(fv reflect.Value, f reflect.StructField, raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	wrong := fmt.Errorf("want %s, not %s", jsonKindOf(fv.Type()), raw)
	switch {
	case fv.Type() == rawMessageType:
		if !bytes.HasPrefix(raw, []byte("{")) {
			return wrong
		}
		obj, err := optionsObject(raw)
		if err != nil {
			return err
		}
		fv.SetBytes(obj)
		return nil
	case fv.Kind() == reflect.Slice:
		var elems []json.RawMessage
		if !bytes.HasPrefix(raw, []byte("[")) || json.Unmarshal(raw, &elems) != nil {
			return wrong
		}
		items := make([]string, len(elems))
		for i, e := range elems {
			if json.Unmarshal(e, &items[i]) != nil {
				return fmt.Errorf("want a list of strings, not %s", raw)
			}
		}
		return setList(fv, f, items)
	case fv.Kind() == reflect.Bool:
		if string(raw) != "true" && string(raw) != "false" {
			return wrong
		}
		return setText(fv, f, string(raw))
	case fv.Kind() == reflect.Int:
		if len(raw) == 0 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
			return wrong
		}
		return setText(fv, f, string(raw))
	}
	var s string
	if !bytes.HasPrefix(raw, []byte(`"`)) || json.Unmarshal(raw, &s) != nil {
		return wrong
	}
	return setText(fv, f, s)
}

// decodeConfigFile reads data over c, which holds the defaults, and records
// each key the file holds in set. It is strict: no unknown key, none twice, no
// null.
func decodeConfigFile(data []byte, c *FileConfig, set map[string]bool) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("empty: a config.json needs at least its mode")
	}
	// Keys twice and nulls; decodeSection refuses an unknown key.
	if err := checkJSONKeys(data); err != nil {
		return err
	}
	obj, err := jsonObject(data)
	if err != nil {
		return err
	}
	return decodeSection(reflect.ValueOf(c).Elem(), obj, "", set)
}

func decodeSection(v reflect.Value, obj map[string]json.RawMessage, prefix string, set map[string]bool) error {
	fields := jsonFields(v.Type())
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		path := joinKey(prefix, key)
		i, ok := fields[key]
		if !ok {
			return fmt.Errorf("unknown key %q", path)
		}
		f, fv, raw := v.Type().Field(i), v.Field(i), obj[key]
		set[path] = true
		var sub map[string]json.RawMessage
		var err error
		redial, isRedial := fv.Addr().Interface().(*Redial)
		switch {
		case f.Type.Kind() == reflect.Map:
			if sub, err = jsonObject(raw); err != nil {
				return fmt.Errorf("key %q: %w", path, err)
			}
			if err := decodeTransports(fv.Addr().Interface().(*TransportsConfig), sub, path, set); err != nil {
				return err
			}
			continue
		case f.Type.Kind() == reflect.Pointer:
			if sub, err = jsonObject(raw); err != nil {
				return fmt.Errorf("key %q: %w", path, err)
			}
			if fv.IsNil() {
				fv.Set(newEntry(f.Type))
			}
			fv = fv.Elem()
		case isRedial:
			var s string
			if json.Unmarshal(raw, &s) == nil && s == "off" {
				redial.Off = true
				continue
			}
			if sub, err = jsonObject(raw); err != nil {
				return fmt.Errorf(`key %q: want "off" or an object, not %s`, path, bytes.TrimSpace(raw))
			}
			redial.Off = false
		case isSection(f.Type):
			if sub, err = jsonObject(raw); err != nil {
				return fmt.Errorf("key %q: %w", path, err)
			}
		default:
			if err := setJSON(fv, f, raw); err != nil {
				return fmt.Errorf("key %q: %w", path, err)
			}
			continue
		}
		if err := decodeSection(fv, sub, path, set); err != nil {
			return err
		}
	}
	return nil
}

func decodeTransports(c *TransportsConfig, obj map[string]json.RawMessage, prefix string, set map[string]bool) error {
	names := transportNames()
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		path := joinKey(prefix, name)
		sub, err := jsonObject(obj[name])
		if err != nil {
			return fmt.Errorf("key %q: %w", path, err)
		}
		switch _, program := sub["program"]; {
		case !program && !slices.Contains(names, name):
			return fmt.Errorf("unknown key %q: this build has %s, and any other needs its %q", path, strings.Join(names, ", "), "program")
		case program && slices.Contains(names, name):
			return fmt.Errorf("key %q: %s is built in: give the program's transport another name", path+".program", name)
		}
		set[path] = true
		if err := decodeSection(reflect.ValueOf(c.list(name)).Elem(), sub, path, set); err != nil {
			return err
		}
	}
	return nil
}

// ConfigFlags keep their text until the configuration is resolved, so a bad
// value is refused with the configuration's exit (78) naming the flag.
type ConfigFlags struct {
	byName map[string]*configFlag
}

type configFlag struct {
	text   string
	set    bool
	isBool bool
}

func (f *configFlag) String() string {
	if f == nil {
		return ""
	}
	return f.text
}

func (f *configFlag) Set(s string) error { f.text, f.set = s, true; return nil }
func (f *configFlag) IsBoolFlag() bool   { return f.isBool }

func BindConfigFlags(fs *flag.FlagSet) *ConfigFlags {
	cf := &ConfigFlags{byName: map[string]*configFlag{}}
	add := func(name, help, def string, isBool bool) {
		f := &configFlag{isBool: isBool}
		cf.byName[name] = f
		fs.Var(f, name, help)
		fs.Lookup(name).DefValue = def
	}
	for _, k := range configKeys() {
		add(k.flag, "config.json's "+k.path+": "+k.field.Tag.Get("help"), k.def, k.field.Type.Kind() == reflect.Bool)
	}
	lists := map[string][]string{}
	var order []string
	for _, e := range grantEntries() {
		if lists[e.flag] == nil {
			order = append(order, e.flag)
		}
		lists[e.flag] = append(lists[e.flag], e.name)
	}
	for _, name := range order {
		add(name, "config.json's "+name+" listed, comma-separated, over the file's: any of "+strings.Join(lists[name], ", ")+"; only this list and the file's grant one", "", false)
	}
	return cf
}

// apply takes the flags given over c. The list flags come first and replace the
// file's lists; a key's flag under an entry that isn't listed then is refused,
// because only the list flags grant.
func (cf *ConfigFlags) apply(c *FileConfig, set map[string]bool) error {
	if cf.byName["transports"].set {
		listed, err := cf.listed("transports", c)
		if err != nil {
			return err
		}
		maps.DeleteFunc(c.Transports, func(name string, t *TransportConfig) bool { return t.Program != "" && !listed[name] })
	}
	for _, e := range grantEntries() {
		f := cf.byName[e.flag]
		if !f.set {
			continue
		}
		listed, err := cf.listed(e.flag, c)
		if err != nil {
			return err
		}
		ev := reflect.ValueOf(c).Elem().FieldByIndex(e.index)
		tc, isTransport := ev.Addr().Interface().(*TransportsConfig)
		switch {
		case isTransport && listed[e.name]:
			tc.list(e.name)
		case isTransport:
			delete(*tc, e.name)
		case listed[e.name] && ev.IsNil():
			ev.Set(newEntry(ev.Type()))
		case !listed[e.name]:
			ev.Set(reflect.Zero(ev.Type()))
		}
		set[e.path] = listed[e.name]
	}
	var errs []error
	for _, k := range configKeys() {
		f := cf.byName[k.flag]
		if !f.set {
			continue
		}
		if err := cf.applyKey(c, k, f.text, set); err != nil {
			errs = append(errs, fmt.Errorf("flag -%s: %w", k.flag, err))
		}
	}
	return errors.Join(errs...)
}

func (cf *ConfigFlags) applyKey(c *FileConfig, k configKey, text string, set map[string]bool) error {
	root := reflect.ValueOf(c).Elem()
	notListed := fmt.Errorf("%s isn't listed: list it in config.json or with -%s", k.entry, k.grant)
	if k.transport != "" {
		t := c.Transports[k.transport]
		if t == nil {
			return notListed
		}
		root = reflect.ValueOf(t).Elem()
	}
	fv, err := root.FieldByIndexErr(k.index)
	if err != nil { // through the nil pointer of a role not listed
		return notListed
	}
	switch k.field.Type {
	case redialType:
		if text != "off" && text != "on" {
			return fmt.Errorf("%q: want off or on", text)
		}
		if text == "off" {
			for _, sub := range configKeys() {
				if strings.HasPrefix(sub.path, k.path+".") && cf.byName[sub.flag].set {
					return fmt.Errorf("off, with -%s", sub.flag)
				}
			}
		}
		fv.Addr().Interface().(*Redial).Off = text == "off"
	case rawMessageType:
		over, err := optionsObject([]byte(text))
		if err != nil {
			return err
		}
		// Both objects passed optionsObject: nothing fails here.
		merged, err := jsonObject(fv.Bytes())
		if err != nil {
			return err
		}
		if err := json.Unmarshal(over, &merged); err != nil { // its keys over the file's
			return err
		}
		b, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		fv.SetBytes(b)
	default:
		if err := setText(fv, k.field, text); err != nil {
			return err
		}
		// A redial's limit turns it on.
		if r, ok := root.FieldByIndex(k.index[:len(k.index)-1]).Addr().Interface().(*Redial); ok {
			r.Off = false
		}
	}
	set[k.path] = true
	return nil
}

func (cf *ConfigFlags) listed(name string, c *FileConfig) (map[string]bool, error) {
	var known []string
	if name == "transports" {
		known = slices.Sorted(maps.Keys(c.programs()))
	}
	for _, e := range grantEntries() {
		if e.flag == name {
			known = append(known, e.name)
		}
	}
	listed := map[string]bool{}
	for item := range strings.SplitSeq(cf.byName[name].text, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		if !slices.Contains(known, item) {
			return nil, fmt.Errorf("flag -%s: %q: want any of %s", name, item, strings.Join(known, ", "))
		}
		listed[item] = true
	}
	return listed, nil
}
