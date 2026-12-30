//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab/devicetest/evidence"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab/devicetest/plan"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab/devicetest/safety"
)

// The user side's steps without root: plans of asks need no helper, and
// one that changes something talks to fakeHelper, the test binary
// answering the helper's protocol (nothing runs as root, nothing reaches
// the host).

// fakeHelperEnv makes the test binary fakeHelper.
const fakeHelperEnv = "TPDT_FAKE_HELPER"

// fakeHelperDid is what fakeHelper's undo_last says it undid.
const fakeHelperDid = `2: load pf's main ruleset: "set skip on lo", then /etc/pf.conf: loaded /etc/pf.conf`

// fakeHelper refuses every change naming lo0, as the core refuses lo0's
// load while lo0's skip is already listed, makes every other, and says
// every undo_last undid fakeHelperDid.
func fakeHelper(in io.Reader, out io.Writer) {
	enc := json.NewEncoder(out)
	_ = enc.Encode(safety.Response{OK: true})
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		var req safety.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		resp := safety.Response{ID: req.ID, OK: true}
		switch req.Op {
		case safety.OpDo:
			if req.Change == nil || !strings.Contains(string(req.Change.Params), `"lo0"`) {
				break
			}
			resp.OK, resp.Err = false, `load pf's main ruleset: "set skip on lo0", then /etc/pf.conf: refused: pf-skip differs from the baseline`
		case safety.OpUndoLast:
			resp.Did = fakeHelperDid
		case safety.OpRestore:
			resp.Result = &safety.Result{Verdict: safety.Clean, By: "the helper: asked"}
			_ = enc.Encode(resp)
			return
		}
		_ = enc.Encode(resp)
	}
}

// typing is the tester's terminal: one line a read, each after its hook,
// then the end of input.
type typing struct {
	lines  []string
	before map[int]func()
	n      int
}

func (t *typing) Read(p []byte) (int, error) {
	if t.n >= len(t.lines) {
		return 0, io.EOF
	}
	if f := t.before[t.n]; f != nil {
		f()
	}
	n := copy(p, t.lines[t.n])
	t.n++
	return n, nil
}

type stepsRun struct {
	r    *runner
	term *bytes.Buffer
}

// newStepsRun is a runner for p's steps alone, its evidence in a
// temporary folder; input reads what the tester types.
func newStepsRun(t *testing.T, p plan.Plan, input func(*runner) io.Reader) stepsRun {
	t.Helper()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	var term bytes.Buffer
	ev, err := evidence.Create(t.TempDir(), p.Ticket, time.Now(), &term)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ev.Close() })
	r := &runner{plan: p, out: &term, ev: ev, deadline: time.Now().Add(p.Budget)}
	r.in = bufio.NewReader(input(r))
	return stepsRun{r: r, term: &term}
}

func asks(texts ...string) []plan.Step {
	var st []plan.Step
	for i, text := range texts {
		st = append(st, plan.Step{Name: fmt.Sprintf("ask-%d", i+1), Ops: []plan.Op{plan.Ask(text)}})
	}
	return st
}

func (s stepsRun) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(s.r.ev.Path, rel))
	return err == nil
}

func (s stepsRun) read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.r.ev.Path, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Input that ends during an ask stops the run there: nobody is left to
// answer the next one.
func TestAnAskAtTheEndOfInputStopsTheRun(t *testing.T) {
	p := plan.Plan{Ticket: "TP-904", Budget: time.Minute, Steps: asks("Turn Wi-Fi off.", "Turn Wi-Fi on.")}
	s := newStepsRun(t, p, func(*runner) io.Reader { return &typing{} })
	each, err := s.r.steps(t.Context())
	if len(each) != 1 || each[0].Done || !errors.Is(err, io.EOF) {
		t.Fatalf("steps: %+v, %v\n%s", each, err, s.term)
	}
	if !strings.Contains(s.read(t, "steps/01-ask-1/ask-001.json"), `"error": "EOF"`) {
		t.Errorf("the ask's record lacks the end of input")
	}
	if s.exists("steps/02-ask-2") {
		t.Errorf("the second step ran:\n%s", s.term)
	}
}

// A Ctrl-C during a step's last ask ends the run before the next step:
// no "step 2" line, no marker for it, no folder.
func TestACtrlCDuringAStepsLastAskStartsNoOtherStep(t *testing.T) {
	p := plan.Plan{Ticket: "TP-905", Budget: time.Minute, Steps: asks("Turn Wi-Fi off.", "Turn Wi-Fi on.")}
	s := newStepsRun(t, p, func(r *runner) io.Reader {
		return &typing{lines: []string{"off\n", "on\n"}, before: map[int]func(){0: func() { r.stopped.Store(true) }}}
	})
	each, err := s.r.steps(t.Context())
	if len(each) != 1 || !each[0].Done || !errors.Is(err, errStopped) {
		t.Fatalf("steps: %+v, %v\n%s", each, err, s.term)
	}
	if strings.Contains(s.term.String(), "step 2") || s.exists("steps/02-ask-2") ||
		strings.Contains(s.read(t, "captures/markers.jsonl"), `"ask-2"`) {
		t.Errorf("the second step started:\n%s", s.term)
	}
}

// A restore between two asks (the dead-man's, its budget run out) is said
// after the first and again right before the second's prompt, and kept
// in the evidence; each prompt says how much of the budget is left.
func TestAnAskSaysTheRunWasRestoredSinceTheLastOne(t *testing.T) {
	p := plan.Plan{Ticket: "TP-906", Budget: 15 * time.Minute, Steps: asks("Connect.", "Browse one light page.")}
	s := newStepsRun(t, p, func(r *runner) io.Reader {
		return &typing{lines: []string{"connected\n", "a page\n"}, before: map[int]func(){0: func() {
			b, _ := json.Marshal(safety.Result{Verdict: safety.Clean, By: "the dead-man: the deadline (15m0s) has passed with no restore making progress"})
			r.ev.WriteFile(fmt.Sprintf("restore/result-%d.json", time.Now().UnixNano()), b)
		}}}
	})
	if each, err := s.r.steps(t.Context()); len(each) != 2 || err != nil {
		t.Fatalf("steps: %+v, %v\n%s", each, err, s.term)
	}
	stopped := `THE RUN STOPPED at \d\d:\d\d:\d\d: the run was restored \(CLEAN\) by the dead-man: the deadline \(15m0s\) has passed with no restore making progress; what you do now isn't recorded`
	for name, re := range map[string]string{
		"the first prompt": `(?m)^\d\d:\d\d:\d\d Connect\. Then type your note, if any, and press Enter \(budget: 1[45]m\d+s left\): `,
		"after the first":  `asked: Connect\..*\n\d\d:\d\d:\d\d ` + stopped + `\n`,
		"before the second": `\n\d\d:\d\d:\d\d ` + stopped + `\n\d\d:\d\d:\d\d Browse one light page\. Then type your note, if any, ` +
			`and press Enter \(budget: 1[45]m\d+s left\): `,
	} {
		if !regexp.MustCompile(re).MatchString(s.term.String()) {
			t.Errorf("%s: no match for %s in\n%s", name, re, s.term)
		}
	}
	if !regexp.MustCompile(stopped).MatchString(s.read(t, "recording-stopped.txt")) {
		t.Errorf("recording-stopped.txt: %s", s.read(t, "recording-stopped.txt"))
	}
	var first, second struct {
		RecordingBefore string `json:"recording_before"`
		RecordingAfter  string `json:"recording_after"`
	}
	_ = json.Unmarshal([]byte(s.read(t, "steps/01-ask-1/ask-001.json")), &first)
	_ = json.Unmarshal([]byte(s.read(t, "steps/02-ask-2/ask-001.json")), &second)
	if first.RecordingBefore != "ok" || !strings.HasPrefix(first.RecordingAfter, "THE RUN STOPPED") ||
		!strings.HasPrefix(second.RecordingBefore, "THE RUN STOPPED") {
		t.Errorf("the asks' records: %+v %+v", first, second)
	}
	s.r.deadline = time.Now().Add(-time.Minute)
	if got := s.r.budgetLeft(); !strings.HasPrefix(got, "the budget ran out at ") {
		t.Errorf("past the deadline: %q", got)
	}
}

// A capture that missed its marker because tcpdump ended (at its packet
// limit, say) says so with tcpdump's own counts and the time it wrote
// them; one with no such words sees nothing.
func TestACaptureThatEndedSaysTcpdumpsCounts(t *testing.T) {
	s := newStepsRun(t, plan.Plan{Ticket: "TP-907", Budget: time.Minute}, func(*runner) io.Reader { return &typing{} })
	s.r.capIface = "en9"
	if why, _ := s.r.captureEnded(); why != "a marker sent on en9 wasn't captured (2 tries): the capture sees nothing" {
		t.Errorf("no stderr: %q", why)
	}
	s.r.ev.WriteFile("captures/en9.tcpdump.err", []byte("tcpdump: listening on en9, link-type EN10MB (Ethernet), snapshot length 128 bytes\n"+
		"200000 packets captured\n200417 packets received by filter\n0 packets dropped by kernel\n"))
	why, at := s.r.captureEnded()
	if why != "tcpdump on en9 ended (200000 packets captured; 200417 packets received by filter; 0 packets dropped by kernel)" ||
		time.Since(at) > time.Minute {
		t.Errorf("ended: %q at %v", why, at)
	}
}

// A change that fails and is passed over: the stop prompt says what the
// plan says to type, and the step's folder says what it holds: listings
// without the change, and an undo of an earlier step's change.
func TestAChangePassedOverLeavesANoteInItsStep(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{Ticket: "TP-908", Budget: time.Minute, Steps: []plan.Step{{Name: "skip-on-lo0", Ops: []plan.Op{
		plan.IfFailed(plan.Do(plan.PfSkip("lo0")), "Refused while lo0's skip is already listed: press Enter."),
		plan.Read("pfctl", "-s", "Interfaces", "-v"),
		plan.UndoLast(),
	}}}}
	s := newStepsRun(t, p, func(*runner) io.Reader { return &typing{lines: []string{"continue\n"}} })
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), fakeHelperEnv+"=1")
	if s.r.c, err = startClient(cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.r.c.restore() })
	each, err := s.r.steps(t.Context())
	if len(each) != 1 || err != nil || newStepsRecord(1, each).RefusedOrFailed != 1 {
		t.Fatalf("steps: %+v, %v\n%s", each, err, s.term)
	}
	if !strings.Contains(s.term.String(), "Refused while lo0's skip is already listed: press Enter. Type continue to go on, or press Enter to restore and end the run:") {
		t.Errorf("the stop prompt:\n%s", s.term)
	}
	note := s.read(t, "steps/01-skip-on-lo0/NOTE.txt")
	for _, want := range []string{
		"Operation 1, this step's change (", "failed and was passed over (continue): ", "refused: pf-skip differs from the baseline",
		"recorded without it",
		"Operation 3, the undo, acted on the newest change still made (not this step's, which failed): " + fakeHelperDid,
	} {
		if !strings.Contains(note, want) {
			t.Errorf("NOTE.txt lacks %q:\n%s", want, note)
		}
	}
}

// fakeRun runs p whole, the test binary's fakeHelper as its helper
// (nothing runs as root, nothing reaches the host), the tester typing
// typed; it returns the evidence folder, run.json and the terminal.
func fakeRun(t *testing.T, p plan.Plan, typed string) (string, runRecord, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var term bytes.Buffer
	r := &runner{plan: p, phys: "en9", out: &term, in: bufio.NewReader(strings.NewReader(typed)),
		helperCommand: func([]string) (*exec.Cmd, error) {
			cmd := exec.Command(self)
			cmd.Env = append(os.Environ(), fakeHelperEnv+"=1")
			return cmd, nil
		}}
	base := t.TempDir()
	if err := r.run(t.Context(), base); (err == nil) != (strings.Contains(term.String(), " recorded: ") ||
		strings.Contains(term.String(), "not run: nothing changed")) {
		t.Errorf("run: %v\n%s", err, term.String())
	}
	m, _ := filepath.Glob(filepath.Join(base, "*-"+p.Ticket))
	if len(m) != 1 {
		t.Fatalf("evidence folders %v\n%s", m, term.String())
	}
	var rec runRecord
	if b, err := os.ReadFile(filepath.Join(m[0], "run.json")); err == nil {
		err = json.Unmarshal(b, &rec)
		if err != nil {
			t.Fatal(err)
		}
	}
	return m[0], rec, term.String()
}

// A step whose change was refused is never counted as changed or as
// recorded: the last line and run.json count the steps that made their
// change, the read-only ones and the refused or failed ones apart from
// the restore's verdict, whatever the tester answered to go on.
func TestTheLastLineCountsOnlyTheChangesMade(t *testing.T) {
	read := plan.Read("pfctl", "-s", "Interfaces", "-v")
	skip := func(name, iface string) plan.Step {
		return plan.Step{Name: name, Ops: []plan.Op{plan.Do(plan.PfSkip(iface)), read}}
	}
	for _, tc := range []struct {
		name                            string
		steps                           []plan.Step
		typed                           string
		changed, readOnly, refused, ran int
		line                            string
	}{
		{"all refused", []plan.Step{skip("skip-a", "lo0"), skip("skip-b", "lo0")}, "yes\ncontinue\ncontinue\n", 0, 0, 2, 2,
			"INCOMPLETE (2 steps refused or failed): 2 of 2 steps ran: 0 changed, 0 read only, 2 refused or failed " +
				"(what they recorded is without what failed); selftest ok; restore CLEAN (nothing to undo)"},
		{"mixed", []plan.Step{{Name: "stock", Ops: []plan.Op{read}}, skip("skip-lo", "lo"), skip("skip-lo0", "lo0")},
			"yes\ncontinue\n", 1, 1, 1, 3,
			"INCOMPLETE (1 steps refused or failed): 3 of 3 steps ran: 1 changed, 1 read only, 1 refused or failed"},
		{"all changed", []plan.Step{skip("skip-a", "lo"), skip("skip-b", "lo")}, "yes\n", 2, 0, 0, 2,
			"recorded: 2 of 2 steps ran: 2 changed, 0 read only, 0 refused or failed; selftest ok; restore CLEAN (nothing to undo)"},
		{"refused, then the run ended there", []plan.Step{skip("skip-a", "lo0"), skip("skip-b", "lo")}, "yes\n\n", 0, 0, 1, 1,
			"INCOMPLETE (1 steps refused or failed, 1 steps never ran): 1 of 2 steps ran: 0 changed, 0 read only, 1 refused or failed"},
	} {
		p := plan.Plan{Ticket: "TP-910", Budget: time.Minute, Steps: tc.steps}
		_, rec, term := fakeRun(t, p, tc.typed)
		st := rec.Steps
		if st.Planned != len(tc.steps) || st.Ran != tc.ran || st.Changed != tc.changed || st.ReadOnly != tc.readOnly ||
			st.RefusedOrFailed != tc.refused || len(st.Each) != tc.ran {
			t.Errorf("%s: run.json's steps: %+v\n%s", tc.name, st, term)
		}
		for _, s := range st.Each {
			if s.Outcome == stepChanged && (s.Made != s.Changes || len(s.Failed) > 0) || s.Outcome == stepRefusedOrFailed && s.Made >= s.Changes {
				t.Errorf("%s: %+v", tc.name, s)
			}
		}
		if !strings.Contains(term, "devicetest TP-910 "+tc.line) {
			t.Errorf("%s: the last line lacks %q:\n%s", tc.name, tc.line, term)
		}
		if rec.Restore == nil || rec.Restore.Verdict != safety.Clean {
			t.Errorf("%s: the restore: %+v", tc.name, rec.Restore)
		}
	}
}

// A yes or continue prompt records which choice it took, never what was
// typed: at the first prompt the tester may type the sudo password early.
// An ask's note is kept as typed.
func TestAPromptForAWordRecordsOnlyTheChoice(t *testing.T) {
	const typed = "s3cret-typed-early"
	dir, _, term := fakeRun(t, plan.Plan{Ticket: "TP-911", Budget: time.Minute, Steps: asks("Turn Wi-Fi off.")}, typed+"\n")
	for _, name := range []string{"harness.log", "notes.md"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || strings.Contains(string(b), typed) || !strings.Contains(string(b), "answered: not yes") && name == "harness.log" ||
			!strings.Contains(string(b), "(sudo asks for your password next):: not yes") && name == "notes.md" {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "run.json")); err == nil || strings.Contains(term, "helper") {
		t.Errorf("ran after %q:\n%s", typed, term)
	}

	p := plan.Plan{Ticket: "TP-912", Budget: time.Minute, Steps: []plan.Step{
		{Name: "skip-lo0", Ops: []plan.Op{plan.Do(plan.PfSkip("lo0"))}}, asks("Turn Wi-Fi off.")[0]}}
	dir, rec, term := fakeRun(t, p, "yes\ncontinue\nmy note: Wi-Fi off\n")
	notes, _ := os.ReadFile(filepath.Join(dir, "notes.md"))
	for _, want := range []string{"(sudo asks for your password next):: yes\n", "end the run:: continue\n", `: "my note: Wi-Fi off"`} {
		if !strings.Contains(string(notes), want) {
			t.Errorf("notes.md lacks %q:\n%s", want, notes)
		}
	}
	if rec.Steps.Ran != 2 {
		t.Errorf("the run: %+v\n%s", rec.Steps, term)
	}
}
