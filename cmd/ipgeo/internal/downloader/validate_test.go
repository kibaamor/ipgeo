package downloader

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/sources"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/testdb"
)

func TestValidateFileSlot_RejectsHTMLBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "poisoned.mmdb")
	if err := os.WriteFile(path, []byte("<html><body>Rate limited</body></html>"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	err := ValidateFileSlot(context.Background(), "mmdb", SlotPrimary, path, filepath.Base(path))
	if err == nil {
		t.Fatal("ValidateFileSlot() error = nil, want rejection")
	}
	if !strings.Contains(err.Error(), "not a valid mmdb database") {
		t.Fatalf("error = %q, want it to name the source type", err)
	}
}

func TestValidateFileSlot_SkipsEmptyType(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "anything.bin")
	if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := ValidateFileSlot(context.Background(), "", SlotPrimary, path, path); err != nil {
		t.Fatalf("ValidateFileSlot(context.Background(), \"\") error = %v, want nil", err)
	}
}

func TestValidateFileSlot_UnknownType(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.bin")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := ValidateFileSlot(context.Background(), "bogus", SlotPrimary, path, path); err == nil {
		t.Fatal(`ValidateFileSlot(context.Background(), "bogus") error = nil, want unknown type error`)
	}
}

// TestValidateFileSlot_AcceptsEveryType proves validation does not reject a
// well-formed file for any supported type.
func TestValidateFileSlot_AcceptsEveryType(t *testing.T) {
	tests := []struct {
		sourceType string
		slot       Slot
		data       []byte
		dest       string
	}{
		{"mmdb", SlotPrimary, testdb.MMDB(), "city.mmdb"},
		{"ipdb", SlotPrimary, testdb.IPDB(), "city.ipdb"},
		{"ip2location", SlotPrimary, testdb.IP2Location(), "city.bin"},
		{"xdb", SlotPrimary, testdb.XDB(4), "ip2region_v4.xdb"},
		{"xdb", SlotCompanion, testdb.XDB(6), "ip2region_v6.xdb"},
	}

	for _, tt := range tests {
		t.Run(tt.sourceType+"_"+string(rune('0'+tt.slot)), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tt.dest)
			if err := os.WriteFile(path, tt.data, 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			if err := ValidateFileSlot(context.Background(), tt.sourceType, tt.slot, path, tt.dest); err != nil {
				t.Fatalf("validation rejected a well-formed %s database: %v", tt.sourceType, err)
			}
		})
	}
}

// TestValidateFileSlot_XDBSlotComesFromConfigNotFilename covers a companion whose name
// carries no version marker: the lookup path opens companion_filename as IPv6
// regardless of its name, so validation must too.
func TestValidateFileSlot_XDBSlotComesFromConfigNotFilename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secondary.xdb")
	if err := os.WriteFile(path, testdb.XDB(6), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := ValidateFileSlot(context.Background(), "xdb", SlotCompanion, path, filepath.Base(path)); err != nil {
		t.Fatalf("a valid IPv6 companion with a non-indicating name was rejected: %v", err)
	}

	// The same bytes must still be rejected in the primary slot, which proves the
	// slot, not the filename, is what decides the IP version.
	if err := ValidateFileSlot(context.Background(), "xdb", SlotPrimary, path, filepath.Base(path)); err == nil {
		t.Fatal("an IPv6 database was accepted in the IPv4 slot")
	}
}

func TestDownloadFiles_RejectsHTMLBodyAndKeepsExistingFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body>Rate limited</body></html>"))
	}))
	defer server.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "GeoLite2-City.mmdb")
	existing := bytes.Repeat([]byte("existing-bytes"), 8)
	if err := os.WriteFile(dest, existing, 0o644); err != nil {
		t.Fatalf("seed dest: %v", err)
	}

	d := &Downloader{httpClient: server.Client()}
	err := d.DownloadFiles(context.Background(), []FileSpec{{
		Name: "GeoLite2",
		Type: "mmdb",
		URLs: []string{server.URL + "/city.mmdb"},
		Path: dest,
	}})
	if err == nil {
		t.Fatal("DownloadFiles() error = nil, want validation failure")
	}

	got, readErr := os.ReadFile(dest)
	if readErr != nil {
		t.Fatalf("read dest: %v", readErr)
	}
	if !bytes.Equal(got, existing) {
		t.Fatalf("destination was replaced by a rejected download")
	}
}

func TestDownloadFiles_RejectsHTMLBodyWithoutExistingFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body>Rate limited</body></html>"))
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "city.mmdb")

	d := &Downloader{httpClient: server.Client()}
	err := d.DownloadFiles(context.Background(), []FileSpec{{
		Name: "GeoLite2",
		Type: "mmdb",
		URLs: []string{server.URL + "/city.mmdb"},
		Path: dest,
	}})
	if err == nil {
		t.Fatal("DownloadFiles() error = nil, want validation failure")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after rejected download: %v", statErr)
	}
}

func TestDownloadFiles_RejectsHTMLBodyAfterGzip(t *testing.T) {
	payload := gzCompress(t, []byte("<html><body>Rate limited</body></html>"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "decompressed.mmdb")

	d := &Downloader{httpClient: server.Client()}
	err := d.DownloadFiles(context.Background(), []FileSpec{{
		Name:           "gzip",
		Type:           "mmdb",
		URLs:           []string{server.URL + "/data.mmdb.gz"},
		Path:           dest,
		AutoDecompress: true,
	}})
	if err == nil {
		t.Fatal("DownloadFiles() error = nil, want validation failure after decompress")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after rejected gzip download: %v", statErr)
	}
}

// TestDownloadFiles_RejectsTruncatedDatabase is the truncated-transfer case: the body
// carries a valid header but is cut short, so only opening the file catches it.
func TestDownloadFiles_RejectsTruncatedDatabase(t *testing.T) {
	full := testdb.MMDB()
	truncated := full[:len(full)/2]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(truncated)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "city.mmdb")
	existing := []byte("previous-database-bytes")
	if err := os.WriteFile(dest, existing, 0o644); err != nil {
		t.Fatalf("seed dest: %v", err)
	}

	d := &Downloader{httpClient: server.Client()}
	err := d.DownloadFiles(context.Background(), []FileSpec{{
		Name: "GeoLite2",
		Type: "mmdb",
		URLs: []string{server.URL + "/city.mmdb"},
		Path: dest,
	}})
	if err == nil {
		t.Fatal("DownloadFiles() error = nil, want a truncated database to be rejected")
	}

	got, readErr := os.ReadFile(dest)
	if readErr != nil {
		t.Fatalf("read dest: %v", readErr)
	}
	if !bytes.Equal(got, existing) {
		t.Fatal("a truncated download replaced the existing file")
	}
}

func TestDownloadFiles_AcceptsValidDownloadForEveryType(t *testing.T) {
	tests := []struct {
		name       string
		sourceType string
		slot       Slot
		data       []byte
		filename   string
	}{
		{"mmdb", "mmdb", SlotPrimary, testdb.MMDB(), "city.mmdb"},
		{"ipdb", "ipdb", SlotPrimary, testdb.IPDB(), "city.ipdb"},
		{"ip2location", "ip2location", SlotPrimary, testdb.IP2Location(), "city.bin"},
		{"xdb primary", "xdb", SlotPrimary, testdb.XDB(4), "ip2region_v4.xdb"},
		{"xdb companion", "xdb", SlotCompanion, testdb.XDB(6), "secondary.xdb"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(tt.data)
			}))
			defer server.Close()

			dest := filepath.Join(t.TempDir(), tt.filename)
			d := &Downloader{httpClient: server.Client()}
			err := d.DownloadFiles(context.Background(), []FileSpec{{
				Name: tt.name,
				Type: tt.sourceType,
				Slot: tt.slot,
				URLs: []string{server.URL + "/" + tt.filename},
				Path: dest,
			}})
			if err != nil {
				t.Fatalf("a well-formed %s download was rejected: %v", tt.sourceType, err)
			}

			got, readErr := os.ReadFile(dest)
			if readErr != nil {
				t.Fatalf("read dest: %v", readErr)
			}
			if !bytes.Equal(got, tt.data) {
				t.Fatal("stored bytes differ from the downloaded body")
			}
		})
	}
}

// TestDownloadFiles_NoTypeStoresBytesVerbatim pins the deliberate no-validation
// path: a spec without a type is not checked at all.
func TestDownloadFiles_NoTypeStoresBytesVerbatim(t *testing.T) {
	payload := []byte("not a database at all")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "anything.bin")
	d := &Downloader{httpClient: server.Client()}
	if err := d.DownloadFiles(context.Background(), []FileSpec{{
		Name: "raw",
		URLs: []string{server.URL + "/anything.bin"},
		Path: dest,
	}}); err != nil {
		t.Fatalf("DownloadFiles() error = %v, want success without a type", err)
	}

	got, readErr := os.ReadFile(dest)
	if readErr != nil {
		t.Fatalf("read dest: %v", readErr)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("stored bytes = %q, want the original payload", got)
	}
}

// TestValidatorCreator_RoutesEverySupportedType proves validation uses the same reader
// constructors the CLI uses at startup, so a type that stopped being routed would not
// silently skip checking.
func TestValidatorCreator_RoutesEverySupportedType(t *testing.T) {
	dir := t.TempDir()
	for _, sourceType := range []string{"mmdb", "xdb", "ipdb", "ip2location"} {
		creator, err := validatorCreator(sourceType, SlotPrimary, filepath.Join(dir, "a.bin"))
		if err != nil {
			t.Fatalf("validatorCreator(%q) error = %v", sourceType, err)
		}
		if _, err := creator.Create(); err == nil {
			t.Fatalf("validatorCreator(%q) opened a non-database file", sourceType)
		}
	}
}

func TestValidatorCreator_RejectsUnknownType(t *testing.T) {
	if _, err := validatorCreator("nope", SlotPrimary, "a"); err == nil {
		t.Fatal(`validatorCreator("nope") error = nil, want unknown type error`)
	}
}

// TestValidateFileSlot_CompanionOfNonXDBTypeOpensAsItsOwnDatabase covers the slot
// semantics a single type->reader mapping must not flatten. Only xdb splits a source
// across slots; for the others the companion is an independent database of the same
// kind and validates as a primary file.
func TestValidateFileSlot_CompanionOfNonXDBTypeOpensAsItsOwnDatabase(t *testing.T) {
	tests := []struct {
		sourceType string
		data       []byte
		dest       string
	}{
		{"mmdb", testdb.MMDB(), "asn.mmdb"},
		{"ipdb", testdb.IPDB(), "asn.ipdb"},
		{"ip2location", testdb.IP2Location(), "asn.bin"},
	}

	for _, tt := range tests {
		t.Run(tt.sourceType, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tt.dest)
			if err := os.WriteFile(path, tt.data, 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			if err := ValidateFileSlot(context.Background(), tt.sourceType, SlotCompanion, path, tt.dest); err != nil {
				t.Fatalf("a valid %s companion was rejected: %v", tt.sourceType, err)
			}
		})
	}
}

// TestValidateFileSlot_RejectsAFileThatOpensButCannotAnswer covers the gap a shallow
// reader creates. `ip2loc.OpenDB` reads the 64-byte header and stops, never comparing
// the declared size against the real one, so a truncated BIN opens cleanly and then
// fails every lookup. The file exists, so it is never re-downloaded: the tool stays
// broken until someone removes it.
//
// The whole set is asserted, because validation must reject a truncated database for
// every type. The other three walk structure a truncated file cannot satisfy.
func TestValidateFileSlot_RejectsAFileThatOpensButCannotAnswer(t *testing.T) {
	full := testdb.IP2Location()

	tests := []struct {
		name       string
		sourceType string
		data       []byte
	}{
		// The header alone opens.
		{"ip2location header only", "ip2location", full[:64]},
		// Cut inside the data row, which starts at offset 64 and is 16 bytes long.
		// Any truncation before offset 80 leaves the row unreachable.
		{"ip2location truncated mid-row", "ip2location", full[:76]},
		{"mmdb truncated", "mmdb", testdb.MMDB()[:40]},
		{"ipdb truncated", "ipdb", testdb.IPDB()[:64]},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "truncated.bin")
			if err := os.WriteFile(path, tt.data, 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			err := ValidateFileSlot(context.Background(), tt.sourceType, SlotPrimary, path, "truncated.bin")
			if err == nil {
				t.Fatal("a truncated database was accepted: it opens, but it cannot answer")
			}
			if !strings.Contains(err.Error(), "not a valid "+tt.sourceType+" database") {
				t.Fatalf("error = %q, want it to name the type", err)
			}
		})
	}
}

// TestProbeLookup_OnlyRunsForShallowReaders pins the scope of the probe. Running it
// for every type would be wrong: maxminddb and ipdb-go reject an address whose family
// the database does not carry, so a probe could fail a valid IPv6-only database.
func TestProbeLookup_OnlyRunsForShallowReaders(t *testing.T) {
	for _, sourceType := range []string{"mmdb", "ipdb", "xdb"} {
		if sources.ReaderOpensShallowly(sourceType) {
			t.Fatalf("%s was classified as a shallow reader; opening it already proves it works", sourceType)
		}
	}
	if !sources.ReaderOpensShallowly("ip2location") {
		t.Fatal("ip2location was not classified as a shallow reader, so nothing would probe it")
	}
	if sources.ReaderOpensShallowly("bogus") {
		t.Fatal("an unknown type claimed to open shallowly")
	}
}
