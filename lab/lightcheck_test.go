//go:build lab

package lab_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab/censor"
)

// frameSample is what device-a's active link had written and read at some
// instant between from and to, on the nodes' clock.
type frameSample struct {
	from, to time.Time
	out, in  uint64 // frames, liveness's included
}

// frameSampleEvery is how often sampleFrames reads the counters: each read
// is a docker exec and a status call, 90 of them in a 7.5-minute hold.
const frameSampleEvery = 5 * time.Second

// sampleFrames reads device-a's active link every frameSampleEvery until the
// function it returns, which gives the samples, is called. The status is
// timed in the node: docker exec's own time would blur it.
func sampleFrames(t *testing.T, dev *lab.Node) func() []frameSample {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan []frameSample, 1)
	go func() {
		var samples []frameSample
		for ctx.Err() == nil {
			res, err := dev.Exec(ctx, "sh", "-c", "date +%s%N; thinkpol status -json; echo; date +%s%N")
			if s, ok := parseFrameSample(res.Stdout); ok && err == nil {
				samples = append(samples, s)
			}
			select {
			case <-ctx.Done():
			case <-time.After(frameSampleEvery):
			}
		}
		done <- samples
	}()
	stop := func() []frameSample {
		cancel()
		s := <-done
		done <- s
		return s
	}
	t.Cleanup(func() { stop() })
	return stop
}

// parseFrameSample reads a sample: a time, a status, a time. False without
// an active link (device-a not up yet, or redialling).
func parseFrameSample(out string) (frameSample, bool) {
	out = strings.TrimSpace(out)
	first, rest, ok := strings.Cut(out, "\n")
	i := strings.LastIndexByte(rest, '\n')
	if !ok || i < 0 {
		return frameSample{}, false
	}
	from, err1 := strconv.ParseInt(first, 10, 64)
	to, err2 := strconv.ParseInt(rest[i+1:], 10, 64)
	var st struct {
		DataPlane struct {
			Neighbors []struct {
				Links []struct {
					Active     bool   `json:"active"`
					PacketsOut uint64 `json:"packets_out,string"`
					PacketsIn  uint64 `json:"packets_in,string"`
				} `json:"links"`
			} `json:"neighbors"`
		} `json:"data_plane"`
	}
	if err1 != nil || err2 != nil || json.Unmarshal([]byte(rest[:i]), &st) != nil {
		return frameSample{}, false
	}
	for _, n := range st.DataPlane.Neighbors {
		for _, l := range n.Links {
			if l.Active {
				return frameSample{time.Unix(0, from), time.Unix(0, to), l.PacketsOut, l.PacketsIn}, true
			}
		}
	}
	return frameSample{}, false
}

// lightCheckSlack is how long after a frame is counted at one end its
// record may be traced, or the reverse: room for the censor's queue and a
// loaded machine.
const lightCheckSlack = 250 * time.Millisecond

// lightCheckSamples is how many quiet samples the check needs, the last
// with half the connection's records behind it.
const lightCheckSamples = 3

// oneRecordPerFrame checks a held link from wireguard-rhythm's trace and
// the samples of its counters (TP-304's gate 1, "the light check"): each
// way, its records are its frames, one for one. The link is the first
// connection tunnel names, until it is flagged (the module then stops
// tracing it) or another takes over. What records it carried before its
// first frame (TLS's handshake) is unknown, so the check is that the
// records traced less the frames counted stay the same; only samples with
// no record near them are read, whose counts are exact. A trace that left
// records of the link out (traceUpTo) can't be counted.
func oneRecordPerFrame(trace string, samples []frameSample, tunnel func(censor.FlowKey) bool) (string, error) {
	type record struct {
		end time.Time
		out bool
	}
	var (
		records []record
		link    *censor.FlowKey
		end     time.Time // of the link's trace, zero if it ran to the last
	)
	for line := range strings.Lines(trace) {
		var l censor.WGTraceLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			return "", fmt.Errorf("trace line %q: %w", line, err)
		}
		key, err := censor.ParseFlowKey(l.Flow)
		if err != nil {
			return "", err
		}
		out := tunnel(key)
		if !out {
			if key = key.Reverse(); !tunnel(key) {
				continue
			}
		}
		if link == nil {
			link = &key
		}
		if key == *link && l.Skipped > 0 {
			return "", fmt.Errorf("the trace left %d records of the link out: its records can't be counted", l.Skipped)
		}
		if key != *link || l.Flagged != "" {
			end = l.End
			break
		}
		if l.Size > 0 {
			records = append(records, record{l.End, out})
		}
	}
	if len(records) == 0 {
		return "", fmt.Errorf("no record of the link in the trace")
	}
	var base, last [2]int
	quiet, behind := 0, 0
	for _, s := range samples {
		from, to := s.from.Add(-lightCheckSlack), s.to.Add(lightCheckSlack)
		if from.Before(records[0].end) || !end.IsZero() && to.After(end) {
			continue
		}
		var n [2]int // out, in
		near := false
		for _, r := range records {
			if r.end.After(to) {
				break
			}
			near = near || !r.end.Before(from)
			if r.out {
				n[0]++
			} else {
				n[1]++
			}
		}
		if near {
			continue
		}
		diff := [2]int{n[0] - int(s.out), n[1] - int(s.in)}
		if quiet == 0 {
			base = diff
		}
		quiet, behind, last = quiet+1, n[0]+n[1], n
		if diff != base {
			return "", fmt.Errorf("at %s the link had written %d frames in %d records and read %d in %d, from where its records were %d and %d more than its frames: not one record per frame",
				s.from.Format(time.TimeOnly), s.out, n[0], s.in, n[1], base[0], base[1])
		}
	}
	if quiet < lightCheckSamples || behind < len(records)/2 {
		return "", fmt.Errorf("%d of %d samples were quiet, the last with %d of the link's %d records behind it: too few to count its frames", quiet, len(samples), behind, len(records))
	}
	return fmt.Sprintf("one record per frame: %d records out and %d in, %d and %d of them before its first frame, over %d samples", last[0], last[1], base[0], base[1], quiet), nil
}

// TestOneRecordPerFrame: the light check passes a link whose every frame
// is a record, whatever came before them, and fails one that once wrote
// two frames in one record, either way; it doesn't judge samples beside a
// record, after the link's flag or of the link after it, and says when too
// few are left.
func TestOneRecordPerFrame(t *testing.T) {
	const out, in = "tcp 192.0.2.1:40000->203.0.113.9:443", "tcp 203.0.113.9:443->192.0.2.1:40000"
	start := time.Unix(1_700_000_000, 0).UTC()
	line := func(flow string, at time.Duration, size int, flagged string) string {
		b, err := json.Marshal(censor.WGTraceLine{Flow: flow, End: start.Add(at), Size: size, Flagged: flagged})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	tunnel := func(k censor.FlowKey) bool { return k.DstPort == 443 }
	sample := func(at time.Duration, out, in int) frameSample {
		return frameSample{start.Add(at), start.Add(at + 20*time.Millisecond), uint64(out), uint64(in)}
	}
	// The handshake's records, then each second a frame each way.
	trace := line(out, 0, 53, "") + line(in, 0, 900, "") + line(in, 0, 90, "")
	var good []frameSample
	for i := 1; i <= 10; i++ {
		at := time.Duration(i) * time.Second
		trace += line(out, at, 507, "") + line(in, at+10*time.Millisecond, 507, "")
		good = append(good, sample(at+500*time.Millisecond, i, i))
	}
	changed := func(f func([]frameSample) []frameSample) []frameSample { return f(append([]frameSample(nil), good...)) }
	from := func(i, out, in int) []frameSample {
		return changed(func(s []frameSample) []frameSample {
			for j := i; j < len(s); j++ {
				s[j].out += uint64(out)
				s[j].in += uint64(in)
			}
			return s
		})
	}
	next := strings.ReplaceAll(line(out, 11*time.Second, 507, ""), "40000", "40001")
	for _, c := range []struct {
		name    string
		trace   string
		samples []frameSample
		want    string // in the error, "" for none
	}{
		{"a record a frame", trace, good, ""},
		{"a small record in bulk's line is no record", trace[:len(trace)-1] + "\n" + line(out, 9*time.Second, 0, ""), good, ""},
		{"two frames in a record out", trace, from(6, 1, 0), "not one record per frame"},
		{"two frames in a record in", trace, from(6, 0, 1), "not one record per frame"},
		{"two in the last record", trace, from(9, 1, 0), "not one record per frame"},
		{"a sample beside a record", trace, changed(func(s []frameSample) []frameSample {
			return append(s, sample(10*time.Second+40*time.Millisecond, 9, 9))
		}), ""},
		{"a sample 240 ms after a record", trace, changed(func(s []frameSample) []frameSample {
			return append(s, sample(10*time.Second+250*time.Millisecond, 9, 9))
		}), ""},
		{"a sample 251 ms after a record", trace, changed(func(s []frameSample) []frameSample {
			return append(s, sample(10*time.Second+261*time.Millisecond, 9, 9))
		}), "not one record per frame"},
		{"after the flag", trace + line(out, 11*time.Second, 0, "flagged"), changed(func(s []frameSample) []frameSample { return append(s, sample(12*time.Second, 1, 0)) }), ""},
		{"after the link was replaced", trace + next, changed(func(s []frameSample) []frameSample { return append(s, sample(12*time.Second, 1, 0)) }), ""},
		{"samples of the first half", trace, good[:3], "too few"},
		{"two samples", trace, good[8:], "too few"},
		{"another connection's trace", strings.ReplaceAll(trace, ":443", ":8443"), good, "no record of the link"},
		{"records left out", strings.Replace(trace, `"size":507}`, `"size":507,"skipped":1}`, 1), good, "left 1 records of the link out"},
		{"records left out before the flag", trace + strings.ReplaceAll(line(out, 11*time.Second, 900, "flagged"), `"size":900`, `"size":900,"skipped":1`), good, "left 1 records of the link out"},
		{"another link's records left out", trace + strings.ReplaceAll(next, `"size":507`, `"size":507,"skipped":1`), good, ""},
	} {
		got, err := oneRecordPerFrame(c.trace, c.samples, tunnel)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q, %v; want an error with %q", c.name, got, err, c.want)
		}
	}
}

// TestParseFrameSample: a sample is the active link's counters between two
// times; a status without one is no sample.
func TestParseFrameSample(t *testing.T) {
	status := `{
  "data_plane": {"neighbors": [{"links": [
    {"packets_out": "9", "packets_in": "8"},
    {"active": true, "packets_out": "120", "packets_in": "118"}]}]}
}`
	got, ok := parseFrameSample("1700000000000000000\n" + status + "\n\n1700000000020000000\n")
	want := frameSample{time.Unix(1_700_000_000, 0), time.Unix(1_700_000_000, 20_000_000), 120, 118}
	if !ok || got != want {
		t.Errorf("got %+v, %v, want %+v", got, ok, want)
	}
	for _, out := range []string{"", "1700000000000000000\n", "1700000000000000000\n{}\n\n1700000000020000000\n", "1700000000000000000\nno agent\n1700000000020000000\n"} {
		if got, ok := parseFrameSample(out); ok {
			t.Errorf("%q: %+v, want no sample", out, got)
		}
	}
}
