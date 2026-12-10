package testdb

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	ip2loc "github.com/ip2location/ip2location-go/v9"
	ipdb "github.com/ipipdotnet/ipdb-go"
	"github.com/lionsoul2014/ip2region/binding/golang/service"
	"github.com/oschwald/maxminddb-golang/v2"
)

// TestBuildersAnswerALookup proves each builder produces a file that can serve a
// query, not merely one that opens. A fixture that opens and then fails every lookup
// lets a test prove "the source was reached" while the source returns an error for
// every address.
func TestBuildersAnswerALookup(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	t.Run("mmdb", func(t *testing.T) {
		r, err := maxminddb.Open(write("a.mmdb", MMDB()))
		if err != nil {
			t.Fatalf("maxminddb.Open(): %v", err)
		}
		defer func() { _ = r.Close() }()

		var record struct {
			Country struct {
				ISOCode string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		if err := r.Lookup(netip.MustParseAddr("1.1.1.1")).Decode(&record); err != nil {
			t.Fatalf("Lookup(): %v", err)
		}
		if record.Country.ISOCode != "US" {
			t.Fatalf("Lookup() returned country %q, want the fixture's record", record.Country.ISOCode)
		}
	})

	t.Run("ipdb", func(t *testing.T) {
		db, err := ipdb.NewCity(write("a.ipdb", IPDB()))
		if err != nil {
			t.Fatalf("ipdb.NewCity(): %v", err)
		}
		// A miss is fine (the fixture carries no records); an unsupported IP version
		// is not, because it means the version bitmask is wrong.
		if _, err := db.FindInfo("1.1.1.1", "CN"); err != nil && !errors.Is(err, ipdb.ErrDataNotExists) {
			t.Fatalf("FindInfo(): %v", err)
		}
	})

	t.Run("ip2location", func(t *testing.T) {
		db, err := ip2loc.OpenDB(write("a.bin", IP2Location()))
		if err != nil {
			t.Fatalf("ip2loc.OpenDB(): %v", err)
		}
		defer db.Close()

		// An error here means the reader looked for a data row and could not reach it.
		// The record is asserted too, so the library's "upgrade your data file"
		// placeholder does not pass as a working database.
		rec, err := db.Get_all("192.0.2.1")
		if err != nil {
			t.Fatalf("Get_all() on the fixture failed: %v", err)
		}
		if rec.Country_short != "US" {
			t.Fatalf("Get_all() returned country %q, want the fixture's record", rec.Country_short)
		}
	})

	t.Run("xdb v4 slot", func(t *testing.T) {
		r, err := service.NewIp2RegionWithPath(write("v4.xdb", XDB(4)), "")
		if err != nil {
			t.Fatalf("NewIp2RegionWithPath(v4): %v", err)
		}
		defer r.Close()

		// The fixture carries no records, so a miss is correct; an error would mean the
		// file opened but could not be searched.
		if info, err := r.Search("192.0.2.1"); err != nil {
			t.Fatalf("Search() on the fixture failed: %v", err)
		} else if info != "" {
			t.Fatalf("Search() returned %q, want a miss: the fixture carries no records", info)
		}
	})
}

// TestBuildersOpenWithTheirReaders proves each builder produces a file its real
// reader accepts. Without this, a builder could silently drift from the format
// and make every test that relies on it meaningless.
func TestBuildersOpenWithTheirReaders(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	t.Run("mmdb", func(t *testing.T) {
		p := write("t.mmdb", MMDB())
		r, err := maxminddb.Open(p)
		if err != nil {
			t.Fatalf("maxminddb.Open(): %v", err)
		}
		_ = r.Close()
	})

	t.Run("xdb v4 slot", func(t *testing.T) {
		p := write("v4.xdb", XDB(4))
		r, err := service.NewIp2RegionWithPath(p, "")
		if err != nil {
			t.Fatalf("NewIp2RegionWithPath(v4): %v", err)
		}
		r.Close()
	})

	t.Run("xdb v6 slot", func(t *testing.T) {
		p := write("v6.xdb", XDB(6))
		r, err := service.NewIp2RegionWithPath("", p)
		if err != nil {
			t.Fatalf("NewIp2RegionWithPath(v6): %v", err)
		}
		r.Close()
	})

	t.Run("ipdb", func(t *testing.T) {
		p := write("t.ipdb", IPDB())
		db, err := ipdb.NewCity(p)
		if err != nil {
			t.Fatalf("ipdb.NewCity(): %v", err)
		}
		_ = db
	})

	t.Run("ip2location", func(t *testing.T) {
		p := write("t.bin", IP2Location())
		db, err := ip2loc.OpenDB(p)
		if err != nil {
			t.Fatalf("ip2loc.OpenDB(): %v", err)
		}
		if db == nil {
			t.Fatal("ip2loc.OpenDB() returned nil db")
		}
	})
}
