package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// configDir is a state directory of the right modes holding only file as
// its config.json, or nothing (nil).
func configDir(t *testing.T, file []byte) string {
	t.Helper()
	dir := filepath.Join(trusteddirtest.TempDir(t), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if file != nil {
		writeFile(t, filepath.Join(dir, ConfigFile), file, 0o600)
	}
	return dir
}

// config.json is root's alone, 0600: one others can read, or another
// user's, is refused as a ConfigError, saying what to fix.
func TestTheConfigFileIsRootsAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no owners or modes here yet (TP-047)")
	}
	for _, perm := range []os.FileMode{0o644, 0o640, 0o604} {
		dir := configDir(t, []byte(deviceSample))
		path := filepath.Join(dir, ConfigFile)
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
		err := ApplySettings(&Config{StateDir: dir}, configFlags(t))
		want := fmt.Sprintf("%s: mode %04o: want 0600 (chmod 600 it)", path, perm)
		if err == nil || err.Error() != want || !errors.As(err, new(*ConfigError)) {
			t.Errorf("mode %04o: got %v, want %q", perm, err, want)
		}
	}
	// One others could change is refused as the state directory's other
	// files are.
	dir := configDir(t, []byte(deviceSample))
	if err := os.Chmod(filepath.Join(dir, ConfigFile), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := ApplySettings(&Config{StateDir: dir}, configFlags(t)); err == nil || !strings.Contains(err.Error(), "lets others change it") {
		t.Errorf("mode 0666: got %v", err)
	}
	// Chowning needs root: the owner rule is checked on its own.
	for _, tc := range []struct {
		uid, euid int
		want      string
	}{
		{0, 0, ""},
		{1000, 0, "config.json: owned by uid 1000: want root's (chown root it)"},
		{0, 1000, "config.json: owned by uid 0: want uid 1000's"},
		{1000, 1000, ""},
	} {
		err := checkConfigFileOwnerMode("config.json", tc.uid, tc.euid, 0o600)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != tc.want) {
			t.Errorf("uid %d, agent's %d: got %v, want %q", tc.uid, tc.euid, err, tc.want)
		}
	}
}

// Keys are checked at every depth (TP-183's ceiling and TP-048's toggles
// will nest): exactly, and once per object, each named by its path.
func TestSettingsKeysAreCheckedAtEveryDepth(t *testing.T) {
	type nested struct {
		A *struct {
			B *int `json:"b"`
		} `json:"a"`
		L []struct {
			C int `json:"c"`
		} `json:"l"`
	}
	for file, want := range map[string]string{
		`{"a": {"b": 1}, "l": [{"c": 1}, {"c": 2}]}`: "",
		`{"a": {"b": 1, "b": 2}}`:                    `key "a.b" given twice`,
		`{"a": {"B": 1}}`:                            `unknown key "a.B"`,
		`{"l": [{"c": 1}, {"C": 2}]}`:                `unknown key "l.C"`,
		`{"l": [{"c": 1, "c": 2}]}`:                  `key "l.c" given twice`,
		`{"a": {"b": "1"}}`:                          `key "a.b": want a whole number, not string`,
	} {
		var v nested
		err := decodeSettings([]byte(file), &v)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: got %v, want %q", file, err, want)
		}
	}
}

// The device file is JSON, read strictly, and one that
// can't be read stops the node from starting rather than reading as none.
func TestTheDeviceFileIsStrictJSON(t *testing.T) {
	s := newTestSpace(t)
	for _, tc := range []struct {
		name string
		file string
		want string // "": accepted
	}{
		{"no settings", `{}`, ""},
		{"every key", `{"connect_on_boot": true, "rule_preset": "all-but-domestic", "rules": ["cidr:192.0.2.0/24 -> direct"], "kill_switch": true, "allow_lan": false}`, ""},
		{"empty file", ``, "empty"},
		{"invalid JSON", `{"connect_on_boot": tru}`, "invalid JSON"},
		{"a duplicate key", `{"connect_on_boot": true, "connect_on_boot": false}`, `key "connect_on_boot" given twice`},
		{"an unknown key", `{"kill_swich": true}`, `unknown key "kill_swich"`},
		{"a null toggle", `{"kill_switch": null}`, `key "kill_switch": null`},
		{"on for true", `{"connect_on_boot": "on"}`, `key "connect_on_boot": want true or false, not string`},
		{"a bad preset", `{"rule_preset": "sometimes"}`, `key "rule_preset"`},
		{"a bad rule", `{"rules": ["nonsense"]}`, `key "rules", rule 1`},
		{"null", `{"connect_on_boot": null}`, `key "connect_on_boot": null: leave the key out for the default`},
		{"null in a list", `{"rules": [null]}`, `key "rules": null in a list`},
	} {
		dir := s.stateDir(t, s.b, 1)
		writeFile(t, filepath.Join(dir, DeviceFile), []byte(tc.file), 0o600)
		n, err := Prepare(testConfig(dir), Logs{}, testPlatform())
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), DeviceFile) || !errors.As(err, new(*ConfigError)) {
			t.Errorf("%s: got %v (node %v), want %q", tc.name, err, n != nil, tc.want)
		}
	}
}

// What the service writes, it reads back the same.
func TestTheDeviceFileReadsBackWhatIsWritten(t *testing.T) {
	var l rules.Local
	if err := l.UnmarshalText([]byte("preset everything\ncidr:192.0.2.0/24 -> direct\ndomain:example.net -> block\n")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []DeviceSettings{{}, {ConnectOnBoot: true, Rules: l}} {
		data, err := s.marshal()
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseDeviceSettings(data)
		if err != nil {
			t.Fatalf("%v\n%s", err, data)
		}
		// A person reading the file sees a rule as `status` shows it.
		if len(s.Rules.Rules) > 0 && !bytes.Contains(data, []byte(`"cidr:192.0.2.0/24 -> direct"`)) {
			t.Fatalf("the rule isn't written as is:\n%s", data)
		}
		a, _ := got.Rules.MarshalText()
		b, _ := s.Rules.MarshalText()
		if got.ConnectOnBoot != s.ConnectOnBoot || !bytes.Equal(a, b) {
			t.Fatalf("wrote %+v, read %+v\n%s", s, got, data)
		}
	}
}

// A state directory with rules.local and no device file starts with the
// same preset and own rules; the start writes them into the device file
// (0600) and removes rules.local, and says so. One that holds both (a
// start that stopped between the two) keeps the device file.
func TestRulesLocalIsCarriedOverIntoTheDeviceFile(t *testing.T) {
	s := newTestSpace(t)
	dir := s.stateDir(t, s.b, 1)
	writeFile(t, filepath.Join(dir, LocalRulesFile), []byte("preset everything\ncidr:192.0.2.0/24 -> direct\n"), 0o644)
	var log bytes.Buffer
	logs, err := NewLogs("info", &log)
	if err != nil {
		t.Fatal(err)
	}
	start := func() *Node {
		t.Helper()
		n, err := Prepare(testConfig(dir), logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.Adapters(nil); errors.Is(err, ErrUnsupported) {
			t.Skip(err)
		} else if err != nil {
			t.Fatal(err)
		}
		return n
	}
	n := start()
	if st := n.Status(); st.RulePreset != "everything" || len(n.device.Rules.Rules) != 1 {
		t.Fatalf("started with %q, %+v", st.RulePreset, n.device.Rules)
	}
	if _, err := os.Lstat(filepath.Join(dir, LocalRulesFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rules.local is left: %v", err)
	}
	fi, err := os.Lstat(filepath.Join(dir, DeviceFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the device file: %v %v", fi, err)
	}
	if !strings.Contains(log.String(), "rules.local is removed") {
		t.Fatalf("the log doesn't say so:\n%s", log.String())
	}
	// The next start reads the device file alone.
	n = start()
	if st := n.Status(); st.RulePreset != "everything" || len(n.device.Rules.Rules) != 1 {
		t.Fatalf("restarted with %q, %+v", st.RulePreset, n.device.Rules)
	}
	// Both: rules.local is what a stopped carry-over left, and goes.
	writeFile(t, filepath.Join(dir, LocalRulesFile), []byte("preset space\n"), 0o644)
	n = start()
	if st := n.Status(); st.RulePreset != "everything" {
		t.Fatalf("with both, started with %q", st.RulePreset)
	}
	if _, err := os.Lstat(filepath.Join(dir, LocalRulesFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rules.local is left: %v", err)
	}
	// A server has no rules of its own: nothing is carried over.
	server := s.stateDir(t, s.a, 1)
	writeFile(t, filepath.Join(server, LocalRulesFile), []byte("preset everything\n"), 0o644)
	a, err := Prepare(serverConfig(server), logs, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.carryLocalRules(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(server, DeviceFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a server wrote a device file: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(server, LocalRulesFile)); err != nil {
		t.Fatalf("a server removed rules.local: %v", err)
	}
}
