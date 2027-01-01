package app

import (
	"context"
	"runtime"
	"testing"
	"time"
)

func TestDrainBlocksNewWorkUntilReleaseAndResumesOnTimeout(t *testing.T) {
	gate := &drainGate{}
	finish, _ := gate.enter()
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() { done <- gate.begin(ctx) }()
	for {
		release, ok := gate.enter()
		if !ok {
			break
		}
		release()
		if ctx.Err() != nil {
			t.Fatal("gate never closed")
		}
		runtime.Gosched()
	}
	select {
	case <-done:
		t.Fatal("did not wait for upload")
	default:
	}
	finish()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	gate.resume()
	doneWork, ok := gate.enter()
	if !ok {
		t.Fatal("did not resume")
	}
	cancel()
	if gate.begin(ctx) == nil {
		t.Fatal("cancel ignored")
	}
	doneWork()
	if release, ok := gate.enter(); !ok {
		t.Fatal("gate blocked after cancellation")
	} else {
		release()
	}
}
