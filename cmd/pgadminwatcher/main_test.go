package main

import (
	"testing"
	"time"
)

func TestReconnectDelay(t *testing.T) {
	for attempt, want := range map[int]time.Duration{
		0: time.Second, 3: 8 * time.Second, 5: 32 * time.Second,
		6: time.Minute, 40: time.Minute, 100: time.Minute,
	} {
		if got := reconnectDelay(attempt); got != want {
			t.Errorf("attempt %d: got %s, want %s", attempt, got, want)
		}
	}
}
