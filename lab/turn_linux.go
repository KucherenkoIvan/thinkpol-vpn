package lab

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// turn waits until the machine has CPU to spare, 4 s at most, one lab at a time and those
// of a long test (LongTests) first: a lab's start takes more of it than most of what comes
// after, and tests fail where all start at once.
func turn(long bool) error {
	how := syscall.LOCK_EX // no long one waits
	if long {
		how = syscall.LOCK_SH
	}
	waiting, err := locked("/lab/long", how)
	if err != nil {
		return err
	}
	if !long {
		_ = waiting.Close()
	}
	mine, err := locked("/lab/turn", syscall.LOCK_EX)
	if long {
		_ = waiting.Close()
	}
	if err != nil {
		return err
	}
	defer func() { _ = mine.Close() }()
	for range 4 {
		idle, all, err := cpuTime()
		time.Sleep(time.Second)
		idleNow, allNow, errNow := cpuTime()
		if err = errors.Join(err, errNow); err != nil || 100*(idleNow-idle) > 15*(allNow-all) {
			return err
		}
	}
	return nil
}

func locked(path string, how int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return f, syscall.Flock(int(f.Fd()), how)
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
	idle += iowait + nice
	return idle, idle + user + system + irq + softirq + steal, err
}
