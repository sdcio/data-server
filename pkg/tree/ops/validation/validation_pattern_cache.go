package validation

import (
	"cmp"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	patternIdleTTL       = 30 * time.Minute
	patternSweepInterval = time.Minute
	patternCacheMax      = 10000
)

// compiledPattern is the outcome of translating and compiling a YANG pattern.
// A failed compile is kept too, so a bad pattern is compiled only once.
type compiledPattern struct {
	re        *regexp.Regexp
	goPattern string
	err       error
	lastUsed  atomic.Int64 // clock second of the latest lookup
}

// patternStore caches compiled patterns by raw YANG pattern text, shared by
// all datastores in the process. Entries unused for idleTTL are swept from the
// lookup path at most once per sweepInterval; no background goroutine runs.
// Holding more than maxEntries evicts the longest-idle entries down to 90% of
// maxEntries. A dropped entry is recompiled on its next lookup.
type patternStore struct {
	entries   sync.Map // map[string]*compiledPattern
	size      atomic.Int64
	lastSweep atomic.Int64
	evictMu   sync.Mutex

	idleTTL       int64 // seconds
	sweepInterval int64 // seconds
	maxEntries    int64
	now           func() int64 // monotonic clock in seconds
}

func newPatternStore(idleTTL, sweepInterval time.Duration, maxEntries int, now func() int64) *patternStore {
	s := &patternStore{
		idleTTL:       int64(idleTTL / time.Second),
		sweepInterval: int64(sweepInterval / time.Second),
		maxEntries:    int64(maxEntries),
		now:           now,
	}
	s.lastSweep.Store(now())
	return s
}

var processStart = time.Now()

func monotonicSeconds() int64 {
	return int64(time.Since(processStart) / time.Second)
}

var patternCache = newPatternStore(patternIdleTTL, patternSweepInterval, patternCacheMax, monotonicSeconds)

func (s *patternStore) get(p string) *compiledPattern {
	now := s.now()
	if v, ok := s.entries.Load(p); ok {
		cp := v.(*compiledPattern)
		// Skipping same-second writes keeps hits from contending on the entry.
		if cp.lastUsed.Load() != now {
			cp.lastUsed.Store(now)
		}
		s.maybeSweep(now)
		return cp
	}

	goPattern := yangPatternToGo(p)
	re, err := regexp.Compile(goPattern)
	cp := &compiledPattern{re: re, goPattern: goPattern, err: err}
	cp.lastUsed.Store(now)

	actual, loaded := s.entries.LoadOrStore(p, cp)
	if !loaded && s.size.Add(1) > s.maxEntries {
		s.evictOverflow()
	}
	s.maybeSweep(now)
	return actual.(*compiledPattern)
}

// maybeSweep drops entries idle for longer than idleTTL. Only the caller that
// wins the sweepInterval slot sweeps; everyone else returns immediately.
func (s *patternStore) maybeSweep(now int64) {
	last := s.lastSweep.Load()
	if now-last < s.sweepInterval || !s.lastSweep.CompareAndSwap(last, now) {
		return
	}
	s.entries.Range(func(k, v any) bool {
		if now-v.(*compiledPattern).lastUsed.Load() > s.idleTTL {
			s.remove(k, v)
		}
		return true
	})
}

// evictOverflow drops the longest-idle entries until at most 90% of
// maxEntries remain. Concurrent callers skip while one eviction runs.
func (s *patternStore) evictOverflow() {
	if !s.evictMu.TryLock() {
		return
	}
	defer s.evictMu.Unlock()

	type candidate struct {
		k, v     any
		lastUsed int64
	}
	var all []candidate
	s.entries.Range(func(k, v any) bool {
		all = append(all, candidate{k, v, v.(*compiledPattern).lastUsed.Load()})
		return true
	})
	excess := len(all) - int(s.maxEntries*9/10)
	if excess <= 0 {
		return
	}
	slices.SortFunc(all, func(a, b candidate) int { return cmp.Compare(a.lastUsed, b.lastUsed) })
	for _, c := range all[:excess] {
		s.remove(c.k, c.v)
	}
}

// remove deletes k only while it still maps to v, so an entry stored again
// concurrently is kept.
func (s *patternStore) remove(k, v any) {
	if s.entries.CompareAndDelete(k, v) {
		s.size.Add(-1)
	}
}

func (s *patternStore) len() int {
	return int(s.size.Load())
}
