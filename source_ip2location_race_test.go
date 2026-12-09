package ipgeo

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// minimalIP2LocationDB is the smallest file ip2loc.OpenDB accepts: a 64-byte header
// row with a database type, three column slots, and a product code, which versions
// newer than 2020 require. It is defined here rather than shared with cmd/ipgeo's
// testdb package because the library module must not depend on the CLI module.
func minimalIP2LocationDB() []byte {
	row := make([]byte, 64)
	row[0] = 1  // database type
	row[1] = 3  // database column count
	row[2] = 25 // year (2025)
	row[3] = 1  // month
	row[4] = 1  // day
	row[29] = 1 // product code: required for databases newer than 2020
	row[30] = 1 // product type
	return row
}

// TestOpenIP2Location_ConcurrentOpensAreRaceFree covers the concurrent open: the
// library assigns package-level state on every call, so two goroutines opening a
// database at once perform unsynchronized writes. The values are constants, so lookups
// stay correct, but `-race` reports the writes without the serialization
// openIP2Location applies.
func TestOpenIP2Location_ConcurrentOpensAreRaceFree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ip2location.bin")
	if err := os.WriteFile(path, minimalIP2LocationDB(), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	const openers = 8

	var wg sync.WaitGroup
	errs := make([]error, openers)
	srcs := make([]Source, openers)
	wg.Add(openers)
	for i := range openers {
		go func(i int) {
			defer wg.Done()
			srcs[i], errs[i] = openIP2Location("ip2location", path)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent open %d failed: %v", i, err)
		}
	}
	for _, src := range srcs {
		if err := src.Close(); err != nil {
			t.Fatalf("Close() error: %v", err)
		}
	}
}
