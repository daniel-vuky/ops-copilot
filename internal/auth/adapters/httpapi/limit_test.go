package httpapi

import (
	"testing"
	"time"
)

func TestLimiterDefaults(t *testing.T) {
	t.Parallel()
	if callbackLimit != 10 || callbackWindow != time.Minute || maxTrackedAddrs != 10_000 {
		t.Errorf("limits = %d per %v, %d addresses; want 10 per minute, 10,000", callbackLimit, callbackWindow, maxTrackedAddrs)
	}
}
