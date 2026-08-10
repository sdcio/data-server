package cache

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	cacheconfig "github.com/sdcio/cache/pkg/config"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	"github.com/sdcio/sdc-protos/tree_persist"
)

func newTestLocalCache(t *testing.T) *LocalCache {
	t.Helper()
	c, err := NewLocalCache(&cacheconfig.CacheConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocalCache: %v", err)
	}
	lc, ok := c.(*LocalCache)
	if !ok {
		t.Fatalf("NewLocalCache did not return *LocalCache")
	}
	return lc
}

// TestLocalCache_InstanceIntentGetRoundTrip verifies InstanceIntentModify/InstanceIntentGet
// round-trip a *tree_persist.Intent through the disk-backed store — a regression check
// pinning current decode behavior before extracting it into a shared helper.
func TestLocalCache_InstanceIntentGetRoundTrip(t *testing.T) {
	ctx := context.Background()
	lc := newTestLocalCache(t)

	const cacheName = "ds1"
	if err := lc.InstanceCreate(ctx, cacheName); err != nil {
		t.Fatalf("InstanceCreate: %v", err)
	}

	want := &tree_persist.Intent{
		IntentName: "intent1",
		Priority:   10,
		Root: &tree_persist.TreeElement{
			Name: "root",
		},
	}

	if err := lc.InstanceIntentModify(ctx, cacheName, want); err != nil {
		t.Fatalf("InstanceIntentModify: %v", err)
	}

	got, err := lc.InstanceIntentGet(ctx, cacheName, "intent1")
	if err != nil {
		t.Fatalf("InstanceIntentGet: %v", err)
	}

	if gotName := got.GetName(); gotName != want.GetIntentName() {
		t.Errorf("InstanceIntentGet().GetName() = %q, want %q", gotName, want.GetIntentName())
	}
	if gotPriority := got.GetPriority(); gotPriority != want.GetPriority() {
		t.Errorf("InstanceIntentGet().GetPriority() = %d, want %d", gotPriority, want.GetPriority())
	}
}

// TestLocalCache_RunningRoundTrip verifies InstanceRunningModify/InstanceRunningGet
// are thin passthroughs to the same disk-backed store InstanceIntentGet/Modify use,
// so the local backend's on-disk behavior for "running" is unchanged by the split.
// InstanceRunningGet returns an importer.ImportConfigAdapter — the same mechanical
// "ready for Tree.ImportConfig" shape InstanceIntentGet returns — rather than the
// raw *tree_persist.Intent, so the assertions go through its accessors.
func TestLocalCache_RunningRoundTrip(t *testing.T) {
	ctx := context.Background()
	lc := newTestLocalCache(t)

	const cacheName = "ds1"
	if err := lc.InstanceCreate(ctx, cacheName); err != nil {
		t.Fatalf("InstanceCreate: %v", err)
	}

	want := &tree_persist.Intent{
		IntentName: consts.RunningIntentName,
		Priority:   consts.RunningValuesPrio,
		Root: &tree_persist.TreeElement{
			Name: "root",
		},
	}

	if err := lc.InstanceRunningModify(ctx, cacheName, want); err != nil {
		t.Fatalf("InstanceRunningModify: %v", err)
	}

	got, err := lc.InstanceRunningGet(ctx, cacheName)
	if err != nil {
		t.Fatalf("InstanceRunningGet: %v", err)
	}

	if gotName := got.GetName(); gotName != consts.RunningIntentName {
		t.Errorf("InstanceRunningGet().GetName() = %q, want %q", gotName, consts.RunningIntentName)
	}
	if gotPriority := got.GetPriority(); gotPriority != consts.RunningValuesPrio {
		t.Errorf("InstanceRunningGet().GetPriority() = %d, want %d", gotPriority, consts.RunningValuesPrio)
	}
}

// TestLocalCache_RunningExcludedFromIntentGetAll verifies that once callers ask
// for real intents via InstanceIntentGetAll with running explicitly excluded (the
// pattern every real call site now uses), "running" never shows up, even though
// LocalCache still persists it in the same underlying disk-backed store.
func TestLocalCache_RunningExcludedFromIntentGetAll(t *testing.T) {
	ctx := context.Background()
	lc := newTestLocalCache(t)

	const cacheName = "ds1"
	if err := lc.InstanceCreate(ctx, cacheName); err != nil {
		t.Fatalf("InstanceCreate: %v", err)
	}

	if err := lc.InstanceRunningModify(ctx, cacheName, &tree_persist.Intent{
		IntentName: consts.RunningIntentName,
		Priority:   consts.RunningValuesPrio,
	}); err != nil {
		t.Fatalf("InstanceRunningModify: %v", err)
	}

	realIntent := &tree_persist.Intent{
		IntentName: "intent1",
		Priority:   10,
	}
	if err := lc.InstanceIntentModify(ctx, cacheName, realIntent); err != nil {
		t.Fatalf("InstanceIntentModify: %v", err)
	}

	intentChan := make(chan importer.ImportConfigAdapter)
	errChan := make(chan error, 1)
	go lc.InstanceIntentGetAll(ctx, cacheName, []string{consts.RunningIntentName}, intentChan, errChan)

	var names []string
	for intent := range intentChan {
		names = append(names, intent.GetName())
	}
	if err := <-errChan; err != nil {
		t.Fatalf("InstanceIntentGetAll: %v", err)
	}

	if diff := cmp.Diff([]string{"intent1"}, names); diff != "" {
		t.Errorf("InstanceIntentGetAll names mismatch (-want +got):\n%s", diff)
	}
}

// An abandoned InstanceIntentGetAll must exit cleanly and release the store for both buffered and unbuffered errChan.
func TestLocalCache_InstanceIntentGetAll_AbandonedReleasesStore(t *testing.T) {
	for _, errCap := range []int{0, 1} {
		t.Run(fmt.Sprintf("errChanCap=%d", errCap), func(t *testing.T) {
			ctx := context.Background()
			c, err := NewLocalCache(&cacheconfig.CacheConfig{Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			const name = "ds"
			if err := c.InstanceCreate(ctx, name); err != nil {
				t.Fatal(err)
			}
			for i := range 20 {
				if err := c.InstanceIntentModify(ctx, name, &tree_persist.Intent{IntentName: fmt.Sprintf("intent-%d", i)}); err != nil {
					t.Fatal(err)
				}
			}

			getCtx, cancel := context.WithCancel(ctx)
			intentChan := make(chan importer.ImportConfigAdapter)
			errChan := make(chan error, errCap)
			streamDone := make(chan struct{})
			go func() {
				defer close(streamDone)
				c.InstanceIntentGetAll(getCtx, name, nil, intentChan, errChan)
			}()

			<-intentChan
			time.Sleep(50 * time.Millisecond)
			cancel()

			select {
			case <-streamDone:
			case <-time.After(5 * time.Second):
				t.Fatal("InstanceIntentGetAll blocked after ctx cancellation")
			}
			if errCap > 0 {
				if err := <-errChan; !errors.Is(err, context.Canceled) {
					t.Fatalf("got err %v, want %v", err, context.Canceled)
				}
			}

			done := make(chan error, 1)
			go func() { done <- c.InstanceDelete(ctx, name) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("InstanceDelete blocked: store lock still held by abandoned InstanceIntentGetAll")
			}
		})
	}
}

func TestLocalCache_InstanceIntentGetAll_UnmarshalErrorReleasesStore(t *testing.T) {
	ctx := context.Background()
	raw, err := NewLocalCache(&cacheconfig.CacheConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	lc := raw.(*LocalCache)

	const name = "ds"
	if err := lc.InstanceCreate(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := lc.Cache.InstanceIntentModify(ctx, name, "corrupt", []byte{0xff, 0xff, 0xff}); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if err := lc.InstanceIntentModify(ctx, name, &tree_persist.Intent{IntentName: fmt.Sprintf("intent-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}

	// Unbuffered errChan with no reader yet: the store stream must still be released immediately.
	getCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	intentChan := make(chan importer.ImportConfigAdapter)
	errChan := make(chan error)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		lc.InstanceIntentGetAll(getCtx, name, nil, intentChan, errChan)
	}()

	// Drain any valid intents emitted before the corrupt one, then stop reading errChan briefly.
readLoop:
	for {
		select {
		case _, ok := <-intentChan:
			if !ok {
				break readLoop
			}
		case <-time.After(50 * time.Millisecond):
			break readLoop
		}
	}

	// Even before errChan is read or getCtx is cancelled, InstanceDelete must not deadlock on the store.
	deleted := make(chan error, 1)
	go func() { deleted <- lc.InstanceDelete(ctx, name) }()
	select {
	case err := <-deleted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("InstanceDelete blocked on unmarshal error with unbuffered errChan")
	}

	// Reading errChan receives the unmarshal error and lets InstanceIntentGetAll finish.
	select {
	case err := <-errChan:
		if err == nil {
			t.Fatal("expected unmarshal error, got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unmarshal error")
	}
	select {
	case <-streamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("InstanceIntentGetAll did not return after delivering unmarshal error")
	}
}
