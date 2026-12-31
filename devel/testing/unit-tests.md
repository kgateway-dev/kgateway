# Unit Tests

## Expectations
- Unit tests should be fully self-contained and not modify any global state
- All packages and any exported functions with non-trivial logic require unit tests
- The preferred method of testing multiple scenarios or input is table driven testing
Tests that are platform specific must skip on other platforms with `t.Skip` after checking `runtime.GOOS`.
- Concurrent unit test runs must pass

## Testing time-dependent code
Use [`testing/synctest`](https://pkg.go.dev/testing/synctest) for code driven by timers, timeouts or grace periods, instead of `time.Sleep`, `require.Eventually` or `require.Never` with short real durations. Inside `synctest.Test`, the `time` package uses a fake clock that moves only when every goroutine in the bubble is blocked. Waits take no real time, and a test can check the state just before and exactly at a deadline. Production code can keep calling `time.Now` and `time.AfterFunc` directly.

```go
synctest.Test(t, func(t *testing.T) {
	gate.offer(build) // arms a timer for budget

	time.Sleep(budget - time.Nanosecond) // moves the fake clock
	synctest.Wait()                      // waits for timer callbacks to finish
	require.False(t, published())

	time.Sleep(time.Nanosecond)
	synctest.Wait()
	require.True(t, published())
})
```

`time.Sleep` followed by `synctest.Wait` is common enough to wrap in a helper, such as `advanceFakeClock` in `pkg/kgateway/proxy_syncer`. The linter bans direct `time.Sleep` calls in that package's converted test files. To cover more files, extend the `time.Sleep` exclusion rule in `.golangci.yaml`.

Limits:
- **Mutexes:** a goroutine waiting on a `sync.Mutex` does not count as blocked, so the fake clock stops. A test hangs if it sleeps while holding a lock that another goroutine wants. Keep such a test on the real clock, with a comment saying why (see `gate_lock_race_test.go` in the same package).
- **Subtests:** `t.Run`, `t.Parallel` and `t.Deadline` are not allowed inside a bubble. Call `synctest.Test` inside each subtest instead.
- **Outside the bubble:** real network I/O, other processes and goroutines started outside the bubble are not covered. Do not use synctest for tests with real connections or envtest.

## Debugging
- Ensure that expected/actual are logged and if you can't see a difference, use a diff tool (like text-compare)
- Run with a debugger, adding breakpoints as close as possible to the unexpected behavior, and inspect relevant vars to confirm they appear as expected
