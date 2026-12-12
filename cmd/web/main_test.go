package main

import (
	"testing"

	"github.com/dlclark/regexp2/v2"
	"go.uber.org/goleak"
)

// The syntax highlighter's regexp library runs a clock goroutine for its match
// timeouts, so it has to stop before the leak check.
type stoppingClock struct{ *testing.M }

func (m stoppingClock) Run() int {
	defer regexp2.StopTimeoutClock()
	return m.M.Run()
}

func TestMain(m *testing.M) { goleak.VerifyTestMain(stoppingClock{m}) }
