package proxy_syncer

import (
	"testing/synctest"
	"time"
)

// advanceFakeClock moves a synctest bubble's fake clock forward by d, then waits
// for the timer callbacks that became due, including those due exactly at d, to
// finish or block. Outside a bubble the first Wait panics before the sleep, so a
// test that uses it cannot wait on the real clock by mistake.
func advanceFakeClock(d time.Duration) {
	synctest.Wait()
	time.Sleep(d)
	synctest.Wait()
}
