package lab

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// maxLabs is how many labs are up at once at most: they fit in some 8 GB with their captures.
const maxLabs = 34

// turn waits until a lab may start: one at a time, first those of the lowest rank (ranks),
// while there is CPU to spare or after 4 s without any. A lab's start takes more CPU than
// most of what comes after, and tests fail where all start at once.
func turn(rank int) error {
	waiting, err := locked(rankFile(rank), syscall.LOCK_SH)
	if err != nil {
		return err
	}
	defer func() { _ = waiting.Close() }()
	for {
		mine, err := locked("/lab/turn", syscall.LOCK_EX)
		if err != nil {
			return err
		}
		if noneWaits(rank) {
			defer func() { _ = mine.Close() }()
			break
		}
		_ = mine.Close()
		time.Sleep(time.Second)
	}
	for i := 1; ; i++ {
		idle, all, err := cpuTime()
		time.Sleep(time.Second)
		idleNow, allNow, errNow := cpuTime()
		up, errUp := filepath.Glob("/lab/*/*/pid")
		if err = errors.Join(err, errNow, errUp); err != nil {
			return err
		}
		labs := map[string]bool{}
		for _, node := range up {
			labs[filepath.Dir(filepath.Dir(node))] = true
		}
		if len(labs) < maxLabs && (i >= 4 || 100*(idleNow-idle) > 15*(allNow-all)) {
			return nil
		}
	}
}

func rankFile(rank int) string { return fmt.Sprintf("/lab/rank-%d", rank) }

// noneWaits is whether no lab of a lower rank waits for its turn.
func noneWaits(rank int) bool {
	for r := range rank {
		f, err := locked(rankFile(r), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			return false
		}
		_ = f.Close()
	}
	return true
}

func locked(path string, how int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// cpuTime is how long the machine's CPUs have been idle or at what gives way (a program
// that spins on purpose, a build under nice), and all their time.
func cpuTime() (idle, all int64, err error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, err
	}
	var user, nice, system, iowait, irq, softirq, steal int64
	_, err = fmt.Sscanf(string(b), "cpu %d %d %d %d %d %d %d %d", &user, &nice, &system, &idle, &iowait, &irq, &softirq, &steal)
	idle += nice
	return idle, idle + iowait + user + system + irq + softirq + steal, err
}
