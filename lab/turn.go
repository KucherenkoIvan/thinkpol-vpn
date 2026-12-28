package lab

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"
)

// maxLabs is how many labs of ./lab's tests are up at once at most: they fit in some 8 GB
// with their captures.
const maxLabs = 34

var turns = struct {
	*sync.Cond
	waiting  []int // by rank
	starting bool
	up       int
}{Cond: sync.NewCond(&sync.Mutex{}), waiting: make([]int, len(ranks)+1)}

// turn waits until a lab may start, which leave gives back: one at a time, first those of
// the lowest rank (ranks), while there is CPU to spare or after 4 s without any. A lab's
// start takes more CPU than most of what comes after, and tests fail where all start at once.
func turn(rank int) error {
	turns.L.Lock()
	turns.waiting[rank]++
	for turns.starting || turns.up >= maxLabs || slices.Max(append(turns.waiting[:rank:rank], 0)) > 0 {
		turns.Wait()
	}
	turns.waiting[rank]--
	turns.up++
	turns.starting = true
	turns.L.Unlock()
	defer func() {
		turns.L.Lock()
		defer turns.L.Unlock()
		turns.starting = false
		turns.Broadcast()
	}()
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

func leave() {
	turns.L.Lock()
	defer turns.L.Unlock()
	turns.up--
	turns.Broadcast()
}

// cpuTime is how long the machine's CPUs have been idle, and all their time.
func cpuTime() (idle, all int64, err error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, err
	}
	var user, nice, system, iowait, irq, softirq, steal int64
	_, err = fmt.Sscanf(string(b), "cpu %d %d %d %d %d %d %d %d", &user, &nice, &system, &idle, &iowait, &irq, &softirq, &steal)
	return idle, idle + iowait + user + nice + system + irq + softirq + steal, err
}
