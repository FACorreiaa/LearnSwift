package main

import (
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		// The syntax highlighter's regexp library runs one clock goroutine for
		// its match timeouts. It ends by itself some time after the last match
		// and has no exported way to stop it sooner.
		goleak.IgnoreAnyFunction("github.com/dlclark/regexp2/v2.runClock"))
}
