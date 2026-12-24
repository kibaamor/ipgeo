package sources

import (
	"context"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/kibaamor/ipgeo"
)

func TestCreator_KnownTypes(t *testing.T) {
	for _, sourceType := range []string{"mmdb", "ipdb", "xdb", "ip2location"} {
		t.Run(sourceType, func(t *testing.T) {
			_, err := Creator(Entry{Type: sourceType, Name: "test", Filename: "test.db"}, func(filename string) string {
				return filename
			})
			if err != nil {
				t.Fatalf("Creator() error: %v", err)
			}
		})
	}
}

func TestCreator_UnknownType(t *testing.T) {
	_, err := Creator(Entry{Type: "unknown", Name: "test", Filename: "test.db"}, func(filename string) string {
		return filename
	})
	if err == nil {
		t.Fatal("Creator() error = nil")
	}
}

func TestSelect_FiltersByName(t *testing.T) {
	entries := []Entry{
		{Name: "First", Type: "mmdb", Filename: "first.mmdb"},
		{Name: "Second", Type: "xdb", Filename: "second.xdb"},
	}

	sources, err := Select(entries, "Second")
	if err != nil {
		t.Fatalf("Select() error: %v", err)
	}
	if len(sources) != 1 || sources[0].Name != "Second" {
		t.Fatalf("Select() = %#v, want only Second", sources)
	}
}

func TestFiles_ExpandsPrimaryAndCompanionFiles(t *testing.T) {
	home := t.TempDir()
	entries := []Entry{
		{
			Name:              "GeoLite2",
			Type:              "mmdb",
			Filename:          "GeoLite2-City.mmdb",
			URLs:              []string{"https://example.com/city.mmdb"},
			CompanionFilename: "GeoLite2-ASN.mmdb",
			CompanionURLs:     []string{"https://example.com/asn.mmdb"},
		},
		{
			Name:     "DBIPCityLite",
			Type:     "mmdb",
			Filename: "dbip.mmdb",
			URLs:     []string{"https://example.com/dbip.mmdb"},
		},
	}

	files := Files(entries, func(filename string) string {
		return filepath.Join(home, filename)
	})
	if len(files) != 3 {
		t.Fatalf("files len = %d, want 3", len(files))
	}
	if files[0].Name != "GeoLite2" || files[0].Path != filepath.Join(home, "GeoLite2-City.mmdb") || files[0].URLs[0] != "https://example.com/city.mmdb" {
		t.Fatalf("primary file = %#v", files[0])
	}
	if files[1].Name != "GeoLite2 (companion)" || files[1].Path != filepath.Join(home, "GeoLite2-ASN.mmdb") || files[1].URLs[0] != "https://example.com/asn.mmdb" {
		t.Fatalf("companion file = %#v", files[1])
	}
	if files[2].Name != "DBIPCityLite" || files[2].Path != filepath.Join(home, "dbip.mmdb") || files[2].URLs[0] != "https://example.com/dbip.mmdb" {
		t.Fatalf("second source file = %#v", files[2])
	}
	for i, f := range files {
		if f.Type != "mmdb" {
			t.Fatalf("files[%d].Type = %q, want %q", i, f.Type, "mmdb")
		}
	}

	// SourceName attributes a file back to its source and is the configured name for
	// both of a source's files. Name cannot serve that purpose: the companion's
	// display name is derived and can coincide with another source's name.
	wantSourceNames := []string{"GeoLite2", "GeoLite2", "DBIPCityLite"}
	for i, want := range wantSourceNames {
		if files[i].SourceName != want {
			t.Fatalf("files[%d].SourceName = %q, want %q", i, files[i].SourceName, want)
		}
	}
	if files[1].Name == files[1].SourceName {
		t.Fatalf("companion display name %q is not distinct from its source name", files[1].Name)
	}
}

func TestCacheMaxEntries_Is65536(t *testing.T) {
	if cacheMaxEntries != 65536 {
		t.Fatalf("cacheMaxEntries = %d, want 65536", cacheMaxEntries)
	}
}

// ctxProbeKey marks the caller's context so a test can tell whether the decorator
// chain passed it through unchanged.
type ctxProbeKey struct{}

// ctxProbeSource records the context it was called with and counts calls.
type ctxProbeSource struct {
	calls   int
	gotCtx  context.Context
	probe   any
	missing bool
}

func (s *ctxProbeSource) Name() string { return "probe" }
func (s *ctxProbeSource) Close() error { return nil }

func (s *ctxProbeSource) Lookup(ctx context.Context, _ netip.Addr) (ipgeo.Result, error) {
	s.calls++
	s.gotCtx = ctx
	s.probe = ctx.Value(ctxProbeKey{})
	s.missing = ctx.Value(ctxProbeKey{}) == nil
	return ipgeo.Result{CountryCode: "US"}, nil
}

// TestDecorate_CachedAndUncachedResultsAgree proves the cache wrapper is
// transparent: the result and the reported source name must not depend on whether a
// call was served from cache.
func TestDecorate_CachedAndUncachedResultsAgree(t *testing.T) {
	base := &countingResultSource{
		result: ipgeo.Result{IP: netip.MustParseAddr("1.2.3.4"), Source: "city", CountryCode: "AU"},
	}
	src, err := decorate(ipgeo.Wrap(base)).Create()
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	defer func() { _ = src.Close() }()

	addr := netip.MustParseAddr("1.2.3.4")
	first, err := src.Lookup(context.Background(), addr)
	if err != nil {
		t.Fatalf("first Lookup() error: %v", err)
	}
	second, err := src.Lookup(context.Background(), addr)
	if err != nil {
		t.Fatalf("second Lookup() error: %v", err)
	}

	if first != second {
		t.Fatalf("cached lookup returned a different result: %+v vs %+v", second, first)
	}
	if first.Source != second.Source {
		t.Fatalf("cached lookup reported source %q, want %q", second.Source, first.Source)
	}
	if base.calls != 1 {
		t.Fatalf("underlying calls = %d, want 1", base.calls)
	}
}

// countingResultSource returns a fixed result and counts calls.
type countingResultSource struct {
	calls  int
	result ipgeo.Result
}

func (s *countingResultSource) Name() string { return s.result.Source }
func (s *countingResultSource) Close() error { return nil }

func (s *countingResultSource) Lookup(context.Context, netip.Addr) (ipgeo.Result, error) {
	s.calls++
	return s.result, nil
}

// restoreBaseCreator swaps the undecorated-creator seam for a test and restores
// the real one when the test ends.
func restoreBaseCreator(t *testing.T, creator func(Entry, func(string) string) (ipgeo.SourceCreator, error)) {
	t.Helper()
	orig := baseCreator
	baseCreator = creator
	t.Cleanup(func() { baseCreator = orig })
}

// TestCreator_CachesWithoutConcurrencyDeduplication pins the CLI's decorator policy
// through the chain Creator actually builds: repeated serial lookups reach the
// database once, and the caller's context reaches the database unchanged.
//
// The context probe is what detects a reintroduced Singleflight, which replaces the
// caller's context with context.Background() for the shared call. It goes through
// Creator rather than decorate, so a decorator appended at Creator's return
// statement is also caught.
func TestCreator_CachesWithoutConcurrencyDeduplication(t *testing.T) {
	base := &ctxProbeSource{}
	restoreBaseCreator(t, func(Entry, func(string) string) (ipgeo.SourceCreator, error) {
		return ipgeo.Wrap(base), nil
	})

	creator, err := Creator(Entry{Type: "mmdb", Name: "probe", Filename: "probe.mmdb"}, func(string) string { return "probe.mmdb" })
	if err != nil {
		t.Fatalf("Creator() error: %v", err)
	}
	src, err := creator.Create()
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	defer func() { _ = src.Close() }()

	ctx := context.WithValue(context.Background(), ctxProbeKey{}, "caller-context")
	addr := netip.MustParseAddr("1.2.3.4")
	for range 5 {
		if _, err := src.Lookup(ctx, addr); err != nil {
			t.Fatalf("Lookup() error: %v", err)
		}
	}

	if base.calls != 1 {
		t.Fatalf("underlying calls = %d, want 1 (cache should serve repeats)", base.calls)
	}
	if base.missing {
		t.Fatalf("the source saw a context without the caller's value, which means a " +
			"concurrency-deduplication decorator rewrote it; the CLI pipeline is serial and " +
			"must not decorate with Singleflight")
	}
	if base.probe != "caller-context" {
		t.Fatalf("context value = %v, want %q", base.probe, "caller-context")
	}
}

// uniqueAddrSource answers every address and records how many distinct addresses it
// was asked about, so a test can tell whether repeats reached the database.
type uniqueAddrSource struct {
	lookups  int
	distinct map[netip.Addr]struct{}
}

func (s *uniqueAddrSource) Name() string { return "unique" }
func (s *uniqueAddrSource) Close() error { return nil }

func (s *uniqueAddrSource) Lookup(_ context.Context, addr netip.Addr) (ipgeo.Result, error) {
	s.lookups++
	if s.distinct == nil {
		s.distinct = make(map[netip.Addr]struct{})
	}
	s.distinct[addr] = struct{}{}
	return ipgeo.Result{IP: addr, Source: "unique", CountryCode: "US"}, nil
}

// TestCache_BoundsDistinctAddresses pins that the cache keeps resident memory
// independent of input length: it drives more distinct addresses than the capacity and
// requires the underlying source to see every one, which is only possible if the cache
// evicted rather than grew.
//
// The workload is a fixed number rather than derived from cacheMaxEntries on purpose:
// deriving it makes the test tautological, since raising the capacity also raises the
// loop bound.
func TestCache_BoundsDistinctAddresses(t *testing.T) {
	const total = 200_000 // comfortably above any sane bound; ~82 MB if unbounded

	if total <= int(cacheMaxEntries) {
		t.Fatalf("cacheMaxEntries = %d, which no longer fits under this test's workload of %d; "+
			"the capacity was raised past what the test can distinguish", cacheMaxEntries, total)
	}

	base := &uniqueAddrSource{}
	src, err := decorate(ipgeo.Wrap(base)).Create()
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	defer func() { _ = src.Close() }()

	addr := func(i int) netip.Addr {
		return netip.AddrFrom4([4]byte{byte(10 + i>>24), byte(i >> 16), byte(i >> 8), byte(i)})
	}

	for i := range total {
		if _, err := src.Lookup(context.Background(), addr(i)); err != nil {
			t.Fatalf("Lookup() error: %v", err)
		}
	}
	if len(base.distinct) != total {
		t.Fatalf("underlying source saw %d distinct addresses, want %d", len(base.distinct), total)
	}

	// The first address was evicted, so asking again reaches the source: the cache
	// did not retain everything it had seen.
	before := base.lookups
	if _, err := src.Lookup(context.Background(), addr(0)); err != nil {
		t.Fatalf("Lookup() error: %v", err)
	}
	if base.lookups == before {
		t.Fatalf("the first address was still cached after %d distinct addresses; "+
			"the cache grew past its bound instead of evicting", total)
	}
}

// TestCache_ServesRepeatsWithinCapacity is the other half: below the bound, a
// repeated address must not reach the source again. Without this, a cache that never
// retained anything would also satisfy the boundedness test.
func TestCache_ServesRepeatsWithinCapacity(t *testing.T) {
	base := &uniqueAddrSource{}
	src, err := decorate(ipgeo.Wrap(base)).Create()
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	defer func() { _ = src.Close() }()

	addr := netip.MustParseAddr("1.2.3.4")
	for range 5 {
		if _, err := src.Lookup(context.Background(), addr); err != nil {
			t.Fatalf("Lookup() error: %v", err)
		}
	}
	if base.lookups != 1 {
		t.Fatalf("underlying lookups = %d, want 1: a repeat within capacity must be served from cache", base.lookups)
	}
}

// TestFiles_UsedForLookupMatchesTheReader pins that Files agrees with the reader
// table, so a type cannot be added to one without the other.
func TestFiles_UsedForLookupMatchesTheReader(t *testing.T) {
	want := map[string]bool{
		"mmdb":        true,
		"xdb":         true,
		"ipdb":        false,
		"ip2location": false,
	}
	for sourceType, companionRequired := range want {
		if got := ReaderReadsCompanion(sourceType); got != companionRequired {
			t.Fatalf("ReaderReadsCompanion(%q) = %v, want %v", sourceType, got, companionRequired)
		}

		files := Files([]Entry{{
			Name:              "s",
			Type:              sourceType,
			Filename:          "main.db",
			CompanionFilename: "extra.db",
			CompanionURLs:     []string{"https://example.com/extra.db"},
		}}, func(f string) string { return f })

		if len(files) != 2 {
			t.Fatalf("%s: files = %d, want a primary and a companion", sourceType, len(files))
		}
		if !files[0].UsedForLookup {
			t.Fatalf("%s: the primary file was marked unused, but every type opens it", sourceType)
		}
		if files[1].UsedForLookup != companionRequired {
			t.Fatalf("%s: companion UsedForLookup = %v, want %v", sourceType, files[1].UsedForLookup, companionRequired)
		}
	}
}

// TestReaderReadsCompanion_UnknownType pins the default for an unknown type: nothing
// claims the companion is required, and construction fails loudly.
func TestReaderReadsCompanion_UnknownType(t *testing.T) {
	if ReaderReadsCompanion("bogus") {
		t.Fatal("an unknown type claimed to read its companion")
	}
	if _, err := CreatorForType("bogus", "n", "p", "c"); err == nil {
		t.Fatal("CreatorForType accepted an unknown type")
	}
}

func TestIsSupportedType(t *testing.T) {
	for _, sourceType := range []string{"mmdb", "ipdb", "xdb", "ip2location"} {
		if !IsSupportedType(sourceType) {
			t.Fatalf("IsSupportedType(%q) = false, want true", sourceType)
		}
	}
	if IsSupportedType("unknown") {
		t.Fatal("IsSupportedType(\"unknown\") = true, want false")
	}
}

func TestSelect_NotFound(t *testing.T) {
	entries := []Entry{
		{Name: "First", Type: "mmdb", Filename: "first.mmdb"},
	}
	_, err := Select(entries, "Missing")
	if err == nil {
		t.Fatal("Select() error = nil, want error for missing source")
	}
}

func TestCreators(t *testing.T) {
	entries := []Entry{
		{Name: "test", Type: "mmdb", Filename: "test.mmdb"},
	}
	creators, err := Creators(entries, func(filename string) string { return filename })
	if err != nil {
		t.Fatalf("Creators() error: %v", err)
	}
	if len(creators) != 1 {
		t.Fatalf("Creators() returned %d creators, want 1", len(creators))
	}
}

func TestCreatorForFile(t *testing.T) {
	creator, err := CreatorForFile("mmdb", "test", "main.mmdb", false)
	if err != nil {
		t.Fatalf("CreatorForFile() error: %v", err)
	}
	// Verify the creator can build a source (indicates it's not zero-valued).
	_, err = creator.Create()
	// We expect an error because the file doesn't exist, but the creator itself is valid.
	if err == nil {
		t.Fatal("CreatorForFile() creator.Create() error = nil, want error for missing file")
	}
}

func TestReaderOpensShallowly(t *testing.T) {
	// ip2location opens shallowly (just checks the file header)
	if !ReaderOpensShallowly("ip2location") {
		t.Fatal("ReaderOpensShallowly(\"ip2location\") = false, want true")
	}
	// mmdb opens fully (parses the database)
	if ReaderOpensShallowly("mmdb") {
		t.Fatal("ReaderOpensShallowly(\"mmdb\") = true, want false")
	}
}

func TestDescribe(t *testing.T) {
	entries := []Entry{
		{
			Name:              "GeoLite2",
			Type:              "mmdb",
			Filename:          "GeoLite2-City.mmdb",
			CompanionFilename: "GeoLite2-ASN.mmdb",
		},
	}
	descriptors := Describe(entries, func(filename string) string { return "/home/" + filename })
	if len(descriptors) != 1 {
		t.Fatalf("Describe() returned %d descriptors, want 1", len(descriptors))
	}
	d := descriptors[0]
	if d.Name != "GeoLite2" || d.Type != "mmdb" || d.File != "GeoLite2-City.mmdb" || d.Path != "/home/GeoLite2-City.mmdb" {
		t.Fatalf("descriptor = %#v", d)
	}
	if d.Companion == nil {
		t.Fatal("descriptor.Companion = nil, want non-nil")
	}
	if d.Companion.File != "GeoLite2-ASN.mmdb" || d.Companion.Path != "/home/GeoLite2-ASN.mmdb" {
		t.Fatalf("companion = %#v", d.Companion)
	}
}
