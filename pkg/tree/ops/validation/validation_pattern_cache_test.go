package validation

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct{ sec atomic.Int64 }

func (c *fakeClock) now() int64              { return c.sec.Load() }
func (c *fakeClock) advance(d time.Duration) { c.sec.Add(int64(d / time.Second)) }

func mustGet(t *testing.T, s *patternStore, p string) *compiledPattern {
	t.Helper()
	cp := s.get(p)
	if cp.err != nil {
		t.Fatal(cp.err)
	}
	return cp
}

func cached(s *patternStore, p string) bool {
	_, ok := s.entries.Load(p)
	return ok
}

func TestPatternStore_IdleEviction(t *testing.T) {
	clk := &fakeClock{}
	s := newPatternStore(30*time.Minute, time.Minute, 100, clk.now)

	mustGet(t, s, `stale`)
	mustGet(t, s, `active`)
	for i := 0; i < 31; i++ {
		clk.advance(time.Minute)
		mustGet(t, s, `active`)
	}

	if cached(s, `stale`) {
		t.Fatal("expected idle entry to be swept")
	}
	if !cached(s, `active`) {
		t.Fatal("expected entry in use to stay cached")
	}
	if s.len() != 1 {
		t.Fatalf("size=%d, want 1", s.len())
	}
}

func TestPatternStore_SweepRateLimited(t *testing.T) {
	clk := &fakeClock{}
	s := newPatternStore(0, time.Minute, 100, clk.now)

	mustGet(t, s, `a`)
	clk.advance(30 * time.Second)
	mustGet(t, s, `b`)
	if !cached(s, `a`) {
		t.Fatal("expected no sweep before sweepInterval elapsed")
	}

	clk.advance(30 * time.Second)
	mustGet(t, s, `b`)
	if cached(s, `a`) {
		t.Fatal("expected sweep once sweepInterval elapsed")
	}
}

func TestPatternStore_HardLimit(t *testing.T) {
	clk := &fakeClock{}
	s := newPatternStore(time.Hour, time.Hour, 10, clk.now)

	for i := 0; i < 10; i++ {
		mustGet(t, s, fmt.Sprintf("p%d", i))
		clk.advance(time.Second)
	}
	if s.len() != 10 {
		t.Fatalf("size=%d, want 10 before overflow", s.len())
	}

	mustGet(t, s, `p10`)
	if s.len() != 9 {
		t.Fatalf("size=%d, want 9 after overflow eviction", s.len())
	}
	for _, evicted := range []string{"p0", "p1"} {
		if cached(s, evicted) {
			t.Fatalf("expected longest-idle %s to be evicted", evicted)
		}
	}
	if !cached(s, `p10`) {
		t.Fatal("expected newest entry to stay cached")
	}
}

func TestPatternStore_RecompilesAfterEviction(t *testing.T) {
	clk := &fakeClock{}
	s := newPatternStore(0, time.Second, 100, clk.now)

	first := mustGet(t, s, `[a-z]+`)
	clk.advance(2 * time.Second)
	mustGet(t, s, `other`)
	second := mustGet(t, s, `[a-z]+`)
	if first == second {
		t.Fatal("expected a fresh compile after eviction")
	}
	if !second.re.MatchString("abc") || second.re.MatchString("abc1") {
		t.Fatal("recompiled pattern lost implicit anchoring")
	}
}
