package assertions_test

import (
	"testing"

	"github.com/onsi/gomega/gleak"
	"github.com/onsi/gomega/types"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/test/gomega/assertions"
)

// GoRoutineMonitor asserts through the global Gomega instance, so each test registers t with it.

func TestGoRoutineMonitorNoNewRoutines(t *testing.T) {
	RegisterTestingT(t)
	monitor := assertions.NewGoRoutineMonitor()
	monitor.AssertNoLeaks(&assertions.AssertNoLeaksArgs{})
}

func TestGoRoutineMonitorFailsOnNewRoutines(t *testing.T) {
	RegisterTestingT(t)
	monitor := assertions.NewGoRoutineMonitor()
	ctx := t.Context()
	go func() {
		<-ctx.Done()
	}()

	failures := InterceptGomegaFailures(func() { monitor.AssertNoLeaks(&assertions.AssertNoLeaksArgs{}) })
	Expect(failures).NotTo(BeEmpty())
}

func TestGoRoutineMonitorAllowsExpectedRoutines(t *testing.T) {
	RegisterTestingT(t)
	monitor := assertions.NewGoRoutineMonitor()
	ctx := t.Context()
	go func() {
		<-ctx.Done()
	}()

	monitor.AssertNoLeaks(&assertions.AssertNoLeaksArgs{
		AllowedRoutines: []types.GomegaMatcher{
			gleak.IgnoringInBacktrace("github.com/kgateway-dev/kgateway/v2/test/gomega/assertions_test.TestGoRoutineMonitorAllowsExpectedRoutines"),
		},
	})
}
