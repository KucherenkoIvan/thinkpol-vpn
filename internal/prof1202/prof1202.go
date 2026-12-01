// Package prof1202 is research scaffolding for a lab throughput study, on a
// branch that is never merged: knobs read once from KnobsFile, and CPU
// profiles taken when the lab writes TriggerFile.
package prof1202

import (
	"fmt"
	"os"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KnobsFile holds key=value lines, read once per process.
const KnobsFile = "/tmp/prof1202.knobs"

// TriggerFile holds "<tag> <seconds>": each new tag starts one CPU profile
// of that many seconds in every process that called Watch.
const TriggerFile = "/tmp/prof1202.trigger"

var (
	once  sync.Once
	knobs map[string]string
)

func load() {
	knobs = map[string]string{}
	b, err := os.ReadFile(KnobsFile)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			knobs[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
}

// Int is the knob key as an integer, or def.
func Int(key string, def int) int {
	once.Do(load)
	if v, err := strconv.Atoi(knobs[key]); err == nil {
		return v
	}
	return def
}

// Watch polls TriggerFile and profiles this process (named cmd) on each
// new tag, into /tmp/prof1202-<tag>-<cmd>-<pid>.pprof.
func Watch(cmd string) {
	go func() {
		last := ""
		if b, err := os.ReadFile(TriggerFile); err == nil {
			last = strings.Fields(string(b) + " x")[0]
		}
		for {
			time.Sleep(200 * time.Millisecond)
			b, err := os.ReadFile(TriggerFile)
			if err != nil {
				continue
			}
			f := strings.Fields(string(b))
			if len(f) != 2 || f[0] == last {
				continue
			}
			last = f[0]
			secs, _ := strconv.Atoi(f[1])
			name := fmt.Sprintf("/tmp/prof1202-%s-%s-%d.pprof", f[0], cmd, os.Getpid())
			out, err := os.Create(name)
			if err != nil {
				fmt.Fprintln(os.Stderr, "prof1202:", err)
				continue
			}
			if err := pprof.StartCPUProfile(out); err != nil {
				fmt.Fprintln(os.Stderr, "prof1202:", err)
				_ = out.Close()
				continue
			}
			time.Sleep(time.Duration(secs) * time.Second)
			pprof.StopCPUProfile()
			_ = out.Close()
			_ = os.Chmod(name, 0o644)
		}
	}()
}
