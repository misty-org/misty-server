package db

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// atOnce runs something many times at once and counts how often it worked. Every other time has to fail with refusal.
func atOnce(t *testing.T, times int, refusal error, do func(n int) error) int {
	t.Helper()
	var wait sync.WaitGroup
	var worked atomic.Int64
	begin := make(chan struct{})
	for n := range times {
		wait.Go(func() {
			<-begin
			if err := do(n); err == nil {
				worked.Add(1)
			} else if !errors.Is(err, refusal) {
				t.Errorf("one of %d at once = %v", times, err)
			}
		})
	}
	close(begin)
	wait.Wait()
	return int(worked.Load())
}
