package sim

import (
	"flag"
	"runtime"
	"sync"
	"testing"
)

var seeds = flag.Int("seeds", 200, "кількість seed для симуляційних тестів")

// forSeeds запускає run на багатьох seed паралельно: кожен світ живе у своїй
// горутині й ні з ким не ділить стану.
func forSeeds(t *testing.T, n int, run func(seed uint64) error) {
	t.Helper()
	if testing.Short() {
		n = min(n, 20)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed := 0
	next := make(chan uint64)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for seed := range next {
				if err := run(seed); err != nil {
					mu.Lock()
					if failed++; failed <= 10 {
						t.Errorf("%v", err)
					}
					mu.Unlock()
				}
			}
		})
	}
	for seed := range uint64(n) {
		next <- seed
	}
	close(next)
	wg.Wait()
	if failed > 0 {
		t.Errorf("%d of %d seeds failed", failed, n)
	}
}

// Приймальний тест M1.
func TestAcceptance(t *testing.T) {
	forSeeds(t, *seeds, func(seed uint64) error { return Acceptance(seed).Err })
}

// SIM-1.
func TestSameSeedSameRun(t *testing.T) {
	seen := map[string]bool{}
	for seed := range uint64(5) {
		a, b := Acceptance(seed), Acceptance(seed)
		if a.Trace != b.Trace {
			t.Errorf("seed %d: two runs differ", seed)
		}
		seen[a.Trace] = true
	}
	if len(seen) != 5 {
		t.Error("different seeds give the same run")
	}
}

// Випадкові збої: INV-1…INV-7.
func TestChaos(t *testing.T) {
	forSeeds(t, *seeds, func(seed uint64) error { return Chaos(seed).Err })
}
