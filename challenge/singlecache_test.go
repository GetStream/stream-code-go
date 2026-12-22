package challenge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentSameKeyCoalesces(t *testing.T) {
	cache := NewSingleCache(time.Second)
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	loader := func(ctx context.Context) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return "token-42", nil
	}

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	vals := make(chan string, workers)

	// Start first caller so load is in-flight before the rest arrive.
	wg.Add(1)
	go func() {
		defer wg.Done()
		v, err := cache.GetOrLoad(context.Background(), "alpha", loader)
		if err != nil {
			errs <- err
			return
		}
		vals <- v
	}()
	<-started

	for i := 1; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := cache.GetOrLoad(context.Background(), "alpha", loader)
			if err != nil {
				errs <- err
				return
			}
			vals <- v
		}()
	}

	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	close(vals)

	for err := range errs {
		t.Fatalf("unexpected error: %v", err)
	}
	count := 0
	for v := range vals {
		if v != "token-42" {
			t.Fatalf("got %q, want token-42", v)
		}
		count++
	}
	if count != workers {
		t.Fatalf("got %d results, want %d", count, workers)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader called %d times, want 1", got)
	}

	// Hit cached entry concurrently to exercise race detector on hits/reads.
	var hitWG sync.WaitGroup
	for i := 0; i < 32; i++ {
		hitWG.Add(1)
		go func() {
			defer hitWG.Done()
			v, err := cache.GetOrLoad(context.Background(), "alpha", loader)
			if err != nil || v != "token-42" {
				t.Errorf("cached read failed: val=%q err=%v", v, err)
			}
		}()
	}
	hitWG.Wait()
}

func TestDifferentKeysRunConcurrently(t *testing.T) {
	cache := NewSingleCache(time.Second)
	var inFlight atomic.Int32
	bothRunning := make(chan struct{})

	loader := func(key string) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			if inFlight.Add(1) == 2 {
				close(bothRunning)
			}
			select {
			case <-bothRunning:
				return "val-" + key, nil
			case <-time.After(300 * time.Millisecond):
				return "", fmt.Errorf("keys did not run concurrently")
			}
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for _, k := range []string{"k1", "k2"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			v, err := cache.GetOrLoad(context.Background(), key, loader(key))
			if err != nil {
				errCh <- err
				return
			}
			if v != "val-"+key {
				errCh <- fmt.Errorf("got %q, want %q", v, "val-"+key)
			}
		}(k)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}
}

func TestFirstCallerCancelDoesNotBreakWaiter(t *testing.T) {
	cache := NewSingleCache(time.Second)
	var startedOnce sync.Once
	var loaderCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	loader := func(ctx context.Context) (string, error) {
		loaderCalls.Add(1)
		startedOnce.Do(func() { close(started) })
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return "shared-value", nil
		}
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() {
		_, err := cache.GetOrLoad(ctx1, "shared", loader)
		err1Ch <- err
	}()
	<-started

	res2Ch := make(chan string, 1)
	err2Ch := make(chan error, 1)
	go func() {
		v, err := cache.GetOrLoad(context.Background(), "shared", loader)
		res2Ch <- v
		err2Ch <- err
	}()

	// Let caller 2 subscribe to the in-flight load, then cancel caller 1.
	time.Sleep(30 * time.Millisecond)
	cancel1()

	select {
	case err := <-err1Ch:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller 1 error = %v, want context.Canceled", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("caller 1 did not return promptly after context cancel")
	}

	close(release)

	select {
	case err := <-err2Ch:
		if err != nil {
			t.Fatalf("caller 2 failed after caller 1 canceled: %v", err)
		}
		if v := <-res2Ch; v != "shared-value" {
			t.Fatalf("caller 2 got %q, want shared-value", v)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("caller 2 timed out waiting for result")
	}
	if got := loaderCalls.Load(); got != 1 {
		t.Fatalf("loader called %d times, want 1", got)
	}
}

func TestErrorIsNotCachedAndTTLExpires(t *testing.T) {
	cache := NewSingleCache(40 * time.Millisecond)
	boom := errors.New("upstream down")

	var n atomic.Int32
	_, err := cache.GetOrLoad(context.Background(), "ephemeral", func(ctx context.Context) (string, error) {
		n.Add(1)
		return "", boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got err %v, want %v", err, boom)
	}

	v, err := cache.GetOrLoad(context.Background(), "ephemeral", func(ctx context.Context) (string, error) {
		n.Add(1)
		return "v1", nil
	})
	if err != nil || v != "v1" {
		t.Fatalf("second load after error got (%q, %v), want (v1, nil)", v, err)
	}

	time.Sleep(60 * time.Millisecond)

	v, err = cache.GetOrLoad(context.Background(), "ephemeral", func(ctx context.Context) (string, error) {
		n.Add(1)
		return "v2", nil
	})
	if err != nil || v != "v2" {
		t.Fatalf("reload after TTL got (%q, %v), want (v2, nil)", v, err)
	}
	if got := n.Load(); got != 3 {
		t.Fatalf("loader calls = %d, want 3", got)
	}
}
