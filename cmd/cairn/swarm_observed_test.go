package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestSwarmLiveStreamPublishesReaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop := newSwarmPaneLoop(func(ctx context.Context) swarmPaneObservation {
			<-ctx.Done()
			return swarmPaneObservation{Status: "unavailable", Error: ctx.Err().Error()}
		}, time.Second, time.Minute)
		loop.acquire()
		defer loop.release()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		woke := make(chan struct{})
		go func() {
			loop.first(ctx, time.Minute)
			close(woke)
		}()
		synctest.Wait()
		time.Sleep(20 * time.Second)
		synctest.Wait()

		select {
		case <-woke:
		default:
			t.Error("the reader timeout did not wake the waiting page")
		}
		latest, stale, ok := loop.get(time.Now())
		if !ok || stale || latest.Status != "unavailable" || latest.Error != context.DeadlineExceeded.Error() {
			t.Errorf("want a fresh timeout observation, got %+v (stale %t, present %t)", latest, stale, ok)
		}
	})
}
