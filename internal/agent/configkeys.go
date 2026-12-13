package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// keyKind is what a config.json key holds.
type keyKind int

const (
	// leafKey holds one value: a string, a bool, a number, a duration or a
	// list.
	leafKey keyKind = iota
	// offKey is a section that may be "off" instead (Redial): its own
	// flag takes off or on.
	offKey
	// optionsKey is a transport's options object, the plugin's.
	optionsKey
)

// configKey is one key of FileConfig, found by walking its tags.
type configKey struct {
	path  string // the key path: dns.upstream
	flag  string // its flag's name: dns.upstream
	kind  keyKind
	field reflect.StructField
	// entry is the listed entry the key belongs to (transports.reality),
	// grant the list flag that lists it; both empty outside one.
	entry, grant string
}

// grantEntry is an entry a list flag lists: a transport or a server role.
type grantEntry struct {
	flag string // the list flag: transports, server.roles
	name string // what the flag lists it as: reality, egress
	path string // its key: transports.reality, server.egress
}

var (
	offableType     = reflect.TypeFor[interface{ offable() }]()
	rawMessageType  = reflect.TypeFor[json.RawMessage]()
	durationType    = reflect.TypeFor[time.Duration]()
	offDurationType = reflect.TypeFor[OffDuration]()
	fileConfigType  = reflect.TypeFor[FileConfig]()
)

// walkedConfig is FileConfig walked once: its keys and its entries.
var walkedConfig = sync.OnceValues(func() ([]configKey, []grantEntry) { return walkConfig(fileConfigType) })

// configKeys and grantEntries are FileConfig's, in field order.
func configKeys() []configKey { keys, _ := walkedConfig(); return keys }

func grantEntries() []grantEntry { _, entries := walkedConfig(); return entries }

// walkConfig lists t's keys and entries. It panics on tags that can't
// work: a number or a duration without both bounds, a string with both an
// enum and a check.
func walkConfig(t reflect.Type) (keys []configKey, entries []grantEntry) {
	var walk func(t reflect.Type, prefix, entry, grant string)
	walk = func(t reflect.Type, prefix, entry, grant string) {
		for i := range t.NumField() {
			f := t.Field(i)
			name := jsonName(f)
			if name == "" || name == "-" {
				continue
			}
			path := joinKey(prefix, name)
			e, g := entry, grant
			if lg, ok := f.Tag.Lookup("grant"); ok {
				e, g = path, lg
				entries = append(entries, grantEntry{flag: lg, name: name, path: path})
			}
			k := configKey{path: path, flag: flagName(path), field: f, entry: e, grant: g}
			switch ft := deref(f.Type); {
			case f.Type == rawMessageType:
				k.kind = optionsKey
				keys = append(keys, k)
			case isSection(ft):
				if offable(ft) {
					k.kind = offKey
					keys = append(keys, k)
				}
				walk(ft, path, e, g)
			default:
				checkKeyTags(path, f)
				keys = append(keys, k)
			}
		}
	}
	walk(t, "", "", "")
	return keys, entries
}

// checkKeyTags panics on a leaf's tags that can't work (walkConfig).
func checkKeyTags(path string, f reflect.StructField) {
	_, lo := f.Tag.Lookup("min")
	_, hi := f.Tag.Lookup("max")
	switch _, enum := f.Tag.Lookup("enum"); {
	case (f.Type.Kind() == reflect.Int || f.Type == durationType || f.Type == offDurationType) && (!lo || !hi):
		panic("agent: config.json key " + path + ": a number or a duration needs min and max tags")
	case enum && f.Tag.Get("check") != "":
		panic("agent: config.json key " + path + ": both an enum and a check")
	}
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

// flagName is a key path's flag: the path in kebab-case.
func flagName(path string) string { return strings.ReplaceAll(path, "_", "-") }

// isSection: a struct walked into, not a value of its own.
func isSection(t reflect.Type) bool { return t.Kind() == reflect.Struct && t != offDurationType }

func offable(t reflect.Type) bool { return reflect.PointerTo(t).Implements(offableType) }

// defaultFileConfig is FileConfig with every default tag applied: no
// entry listed.
func defaultFileConfig() FileConfig {
	var c FileConfig
	applyDefaults(reflect.ValueOf(&c).Elem(), "")
	return c
}

// applyDefaults sets each default tag in v, the section at key path
// prefix.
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
		case f.Type.Kind() == reflect.Pointer:
			// A listed entry: nil until listed.
		case isSection(f.Type):
			applyDefaults(fv, path)
			if offable(f.Type) {
				fv.FieldByName("Off").SetBool(def == "off")
			}
		case def == "" && f.Type.Kind() != reflect.Bool:
			// None, or the platform's: the zero value.
		default:
			if err := setText(fv, f, def); err != nil {
				panic(fmt.Sprintf("agent: config.json key %s: bad default %q: %v", path, def, err))
			}
		}
	}
}

// newEntry is a listed entry with its defaults. Its keys' paths aren't
// known here: a bad default panics naming the entry's type.
func newEntry(t reflect.Type) reflect.Value {
	p := reflect.New(t.Elem())
	applyDefaults(p.Elem(), t.Elem().Name())
	return p
}

// setText sets a leaf from its text form, a flag's or a default's: a list
// is comma-separated, an options object JSON.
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
	case fv.Type() == offDurationType:
		if text == "off" {
			fv.Set(reflect.ValueOf(OffDuration{Off: true}))
			return nil
		}
		d, err := boundedDuration(f, text)
		if err != nil {
			return fmt.Errorf("%w, or off", err)
		}
		fv.Set(reflect.ValueOf(OffDuration{D: d}))
	case fv.Type() == durationType:
		d, err := boundedDuration(f, text)
		if err != nil {
			return err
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

func boundedDuration(f reflect.StructField, text string) (time.Duration, error) {
	lo, _ := time.ParseDuration(f.Tag.Get("min"))
	hi, _ := time.ParseDuration(f.Tag.Get("max"))
	d, err := time.ParseDuration(text)
	if err != nil || d < lo || d > hi {
		return 0, fmt.Errorf("%q: want a duration from %v to %v", text, lo, hi)
	}
	return d, nil
}

// checkString checks a string against its enum or its named check.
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
		ups, err := ParseUpstreams(s)
		if err == nil && len(ups) != 1 {
			err = fmt.Errorf("DNS upstream %q: want one IP or IP:port", s)
		}
		return err
	case "prefix":
		_, err := parseEgressPrefix(s)
		return err
	case "rule":
		_, err := netmap.ParseRule(s)
		return err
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

// optionsObject checks that b is one JSON object, with no key twice and no
// null at any depth (the plugin would never see either: encoding/json
// keeps the last of two keys, and reads a null as the default), and
// returns it compacted.
func optionsObject(b []byte) (json.RawMessage, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return nil, errors.New("want a JSON object ({...})")
	}
	if err := checkJSONKeys(b, nil); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return nil, settingsError(err)
	}
	if _, err := jsonObject(out.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// jsonObject splits a JSON object into its keys' raw values.
func jsonObject(b []byte) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) || json.Unmarshal(b, &obj) != nil {
		return nil, errors.New("want a JSON object ({...})")
	}
	return obj, nil
}

// jsonKindOf names the JSON kind a leaf takes.
func jsonKindOf(t reflect.Type) string {
	switch t {
	case rawMessageType:
		return "an object"
	case durationType, offDurationType:
		return "a string"
	}
	return jsonKind(t.Kind().String())
}

// setJSON sets a leaf from the file's raw value, which must be of the
// leaf's JSON kind: a string for a duration, a number for a number.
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

// decodeConfigFile reads config.json's data over c (its defaults): strict
// as NodeFile (decodeSettings's rules), and every value checked and
// bounded, each error naming the key path. It records each key the file
// holds in set.
func decodeConfigFile(data []byte, c *FileConfig, set map[string]bool) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("empty: a config.json needs at least its mode")
	}
	// Keys twice and nulls; decodeSection refuses an unknown key.
	if err := checkJSONKeys(data, nil); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var top json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return settingsError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON: more after the object")
	}
	obj, err := jsonObject(top)
	if err != nil {
		return err
	}
	return decodeSection(reflect.ValueOf(c).Elem(), obj, "", set)
}

func decodeSection(v reflect.Value, obj map[string]json.RawMessage, prefix string, set map[string]bool) error {
	fields := map[string]int{}
	for i := range v.NumField() {
		fields[jsonName(v.Type().Field(i))] = i
	}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		path := joinKey(prefix, key)
		i, ok := fields[key]
		if !ok || key == "-" {
			return fmt.Errorf("unknown key %q", path)
		}
		f, fv, raw := v.Type().Field(i), v.Field(i), obj[key]
		set[path] = true
		var sub map[string]json.RawMessage
		var err error
		switch ft := deref(f.Type); {
		case f.Type.Kind() == reflect.Pointer:
			if sub, err = jsonObject(raw); err != nil {
				return fmt.Errorf("key %q: %w", path, err)
			}
			if fv.IsNil() {
				fv.Set(newEntry(f.Type))
			}
			fv = fv.Elem()
		case isSection(ft) && offable(ft):
			var s string
			if json.Unmarshal(raw, &s) == nil && s == "off" {
				fv.FieldByName("Off").SetBool(true)
				continue
			}
			if sub, err = jsonObject(raw); err != nil {
				return fmt.Errorf(`key %q: want "off" or an object, not %s`, path, bytes.TrimSpace(raw))
			}
			fv.FieldByName("Off").SetBool(false)
		case isSection(ft):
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

// configField is the field at key path in c, and whether it is there: a
// key under an entry that isn't listed isn't.
func configField(c *FileConfig, path string) (reflect.Value, reflect.StructField, bool) {
	v := reflect.ValueOf(c).Elem()
	var f reflect.StructField
	for _, name := range strings.Split(path, ".") {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}, f, false
			}
			v = v.Elem()
		}
		found := false
		for i := range v.NumField() {
			if jsonName(v.Type().Field(i)) == name {
				f, v, found = v.Type().Field(i), v.Field(i), true
				break
			}
		}
		if !found {
			return reflect.Value{}, f, false
		}
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return reflect.Value{}, f, false
		}
		v = v.Elem()
	}
	return v, f, true
}

// ConfigFlags are config.json's flags on up: one per key (configKeys)
// and the list flags that grant (grantEntries). Each keeps its text,
// read when the configuration is resolved, so a bad value is refused
// with the configuration's exit (78) naming the flag.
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

// BindConfigFlags adds config.json's flags to fs.
func BindConfigFlags(fs *flag.FlagSet) *ConfigFlags {
	cf := &ConfigFlags{byName: map[string]*configFlag{}}
	add := func(name, help, def string, isBool bool) {
		f := &configFlag{isBool: isBool}
		cf.byName[name] = f
		fs.Var(f, name, help)
		fs.Lookup(name).DefValue = def
	}
	for _, k := range configKeys() {
		help := "config.json's " + k.path + ": " + k.field.Tag.Get("help")
		if env := legacyEnv(k.flag); env != "" {
			help += "; without a config.json also (env " + env + ")"
		}
		add(k.flag, help, k.field.Tag.Get("default"), k.kind == leafKey && k.field.Type.Kind() == reflect.Bool)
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

// Given is whether the flag of that name was given.
func (cf *ConfigFlags) Given(name string) bool {
	f := cf.byName[name]
	return f != nil && f.set
}

// GivenNames are the names of the flags given, sorted.
func (cf *ConfigFlags) GivenNames() []string {
	var names []string
	for name, f := range cf.byName {
		if f.set {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// apply takes the flags given over c (the file's over the defaults):
// first the list flags, which replace the file's lists, then each key's.
// A key's flag under an entry that isn't listed then is refused: only the
// list flags grant. It records each key a flag set in set.
func (cf *ConfigFlags) apply(c *FileConfig, set map[string]bool) error {
	for _, e := range grantEntries() {
		f := cf.byName[e.flag]
		if !f.set {
			continue
		}
		listed, err := cf.listed(e.flag)
		if err != nil {
			return err
		}
		fv, _, _ := configField(c, parentKey(e.path))
		ev := fv.FieldByName(fieldNameOf(fv.Type(), e.name))
		switch {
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
	if k.entry != "" {
		if _, _, ok := configField(c, k.entry); !ok {
			return fmt.Errorf("%s isn't listed: list it in config.json's %s or with -%s", k.entry, parentKey(k.entry), k.grant)
		}
	}
	fv, _, _ := configField(c, k.path)
	switch k.kind {
	case offKey:
		switch text {
		case "off", "on":
		default:
			return fmt.Errorf("%q: want off or on", text)
		}
		if text == "off" {
			for _, sub := range configKeys() {
				if strings.HasPrefix(sub.path, k.path+".") && cf.Given(sub.flag) {
					return fmt.Errorf("off, with -%s", sub.flag)
				}
			}
		}
		fv.FieldByName("Off").SetBool(text == "off")
	case optionsKey:
		over, err := optionsObject([]byte(text))
		if err != nil {
			return err
		}
		// Both objects passed optionsObject: neither fails here.
		merged, err := jsonObject(fv.Bytes())
		if err != nil {
			return err
		}
		overKeys, err := jsonObject(over)
		if err != nil {
			return err
		}
		maps.Copy(merged, overKeys)
		b, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		fv.SetBytes(b)
	default:
		if err := setText(fv, k.field, text); err != nil {
			return err
		}
		// A limit of an offable section turns it on.
		if pv, pf, ok := configField(c, parentKey(k.path)); ok && pf.Type != nil && isSection(pv.Type()) && offable(pv.Type()) {
			pv.FieldByName("Off").SetBool(false)
		}
	}
	set[k.path] = true
	return nil
}

// listed reads a list flag: each name must be one it lists.
func (cf *ConfigFlags) listed(name string) (map[string]bool, error) {
	var known []string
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

func parentKey(path string) string {
	i := strings.LastIndexByte(path, '.')
	if i < 0 {
		return ""
	}
	return path[:i]
}

// fieldNameOf is the Go name of struct t's field tagged json:"key".
func fieldNameOf(t reflect.Type, key string) string {
	for i := range t.NumField() {
		if jsonName(t.Field(i)) == key {
			return t.Field(i).Name
		}
	}
	panic("agent: no config.json key " + key + " in " + t.String())
}
