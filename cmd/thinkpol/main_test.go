package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(context.Background(), env{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut}, args)
	return code, out.String(), errOut.String()
}

func TestVersionPrintsVersion(t *testing.T) {
	code, stdout, stderr := runCLI(t, "version")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.HasPrefix(stdout, "thinkpol ") || !strings.HasSuffix(stdout, " "+runtime.GOOS+"/"+runtime.GOARCH+"\n") {
		t.Fatalf("unexpected output %q", stdout)
	}
}

func TestVersionComesFromLinkerFlag(t *testing.T) {
	defer func(v string) { version = v }(version)
	version = "v1.2.3"
	if _, stdout, _ := runCLI(t, "version"); !strings.HasPrefix(stdout, "thinkpol v1.2.3 ") {
		t.Fatalf("unexpected output %q", stdout)
	}
}

func TestVersionFallsBackToDev(t *testing.T) {
	defer func(v string) { version = v }(version)
	version = ""
	// test binaries carry no VCS version, as with `go run`
	if got := resolveVersion(); got != "dev" {
		t.Fatalf("resolveVersion() = %q, want dev", got)
	}
}

func TestUsageErrorPrintsCommandSynopsis(t *testing.T) {
	code, _, stderr := runCLI(t, "version", "extra")
	if code != exitUsage || !strings.HasPrefix(stderr, "usage: thinkpol version\n") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestUnknownCommandFails(t *testing.T) {
	code, _, stderr := runCLI(t, "nope")
	if code != exitUsage || !strings.Contains(stderr, `unknown command "nope"`) {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestNoCommandPrintsUsage(t *testing.T) {
	code, _, stderr := runCLI(t)
	if code != exitUsage || !strings.Contains(stderr, "  version") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestHelpListsVisibleCommands(t *testing.T) {
	code, stdout, _ := runCLI(t, "help")
	if code != 0 || !strings.Contains(stdout, "  version") || !strings.Contains(stdout, "  t a") {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	if strings.Contains(stdout, "t hidden") {
		t.Fatalf("hidden command listed: %q", stdout)
	}
}

func TestVersionHelpExitsZero(t *testing.T) {
	code, _, stderr := runCLI(t, "version", "-h")
	if code != 0 || !strings.HasPrefix(stderr, "usage: thinkpol version\n") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestRegisterRejectsCommandThatIsAGroupPrefix(t *testing.T) {
	for _, path := range []string{"t", "t a x", "version x"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("register(%q) did not panic", path)
				}
			}()
			register(command{path: path, run: runTA})
		}()
		if _, ok := commands[path]; ok {
			t.Errorf("register(%q) panicked but kept the command", path)
		}
	}
}

func TestSynopsisPanicsOnUnknownCommand(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("synopsis of an unknown command did not panic")
		}
	}()
	synopsis(io.Discard, "no such command")
}

func TestWorkerIsHiddenAndNeedsASpace(t *testing.T) {
	if _, stdout, _ := runCLI(t, "help"); strings.Contains(stdout, "worker") {
		t.Fatalf("worker listed: %q", stdout)
	}
	if code, _, stderr := runCLI(t, "worker"); code != exitUsage || !strings.HasPrefix(stderr, "usage: thinkpol worker -space <id> [-log-level level]") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if code, _, _ := runCLI(t, "worker", "-space", "nothex"); code != exitFailure {
		t.Fatalf("bad space id: exit %d", code)
	}
}

func mustRunCLI(t *testing.T, args ...string) string {
	t.Helper()
	code, stdout, stderr := runCLI(t, args...)
	if code != 0 {
		t.Fatalf("thinkpol %s: exit %d\n%s", strings.Join(args, " "), code, stderr)
	}
	return stdout
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
