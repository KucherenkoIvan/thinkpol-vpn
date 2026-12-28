package lab

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// turn waits until the machine has CPU to spare, 5 s at most, one lab at a time: a lab's
// start takes more of it than most of what comes after, and tests fail where all start at once.
func turn() error {
	f, err := os.OpenFile("/lab/turn", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	for range 10 {
		idle, all, err := cpuTime()
		if err != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
		idleNow, allNow, err := cpuTime()
		if err != nil {
			return err
		}
		if 100*(idleNow-idle) > 15*(allNow-all) {
			return nil
		}
	}
	return nil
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
