// Package bubble is how a test in a testing/synctest bubble lets time go by.
// Outside a bubble its functions panic: there they would really wait.
package bubble

import (
	"testing/synctest"
	"time"
)

// Pass lets d go by, and what it sets off finish. For the test's goroutine.
func Pass(d time.Duration) {
	Sleep(d)
	synctest.Wait()
}

// Sleep is for the bubble's other goroutines: work that takes d.
func Sleep(d time.Duration) {
	if time.Now().Year() > 2001 { // a bubble's clock starts in 2000
		panic("bubble: not in a synctest bubble")
	}
	time.Sleep(d)
}
