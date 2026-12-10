package ipgeo

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ip2loc "github.com/ip2location/ip2location-go/v9"
	"github.com/ipipdotnet/ipdb-go"
)

func TestMMDBSourceLookup(t *testing.T) {
	addr := netip.MustParseAddr("1.2.3.4")
	primary := &fakeMMDBReader{record: cityRecord{}}
	primary.record.Country.ISOCode = "CN"
	primary.record.Country.Names = map[string]string{"en": "China"}
	companion := &fakeMMDBReader{record: cityRecord{AutonomousSystemNumber: 4134, AutonomousSystemOrganization: "ChinaNet"}}
	src := &mmdbSource{name: "mmdb", db: primary, companion: companion}

	result, err := src.Lookup(context.Background(), addr)
	if err != nil {
		t.Fatalf("Lookup() error: %v", err)
	}
	if result.CountryCode != "CN" || result.Country != "China" || result.ASN != 4134 || result.Organization != "ChinaNet" {
		t.Fatalf("result = %#v", result)
	}
	if primary.ip != netip.MustParseAddr("1.2.3.4") || companion.ip != netip.MustParseAddr("1.2.3.4") {
		t.Fatalf("lookup IPs = %v/%v, want 1.2.3.4", primary.ip, companion.ip)
	}
}

func TestMMDBSourceLookupErrors(t *testing.T) {
	sentinelErr := errors.New("lookup failed")
	tests := []struct {
		name string
		src  *mmdbSource
		want error
	}{
		{name: "primary error", src: &mmdbSource{db: &fakeMMDBReader{err: sentinelErr}}, want: sentinelErr},
		{name: "companion error", src: &mmdbSource{db: &fakeMMDBReader{record: cityRecord{AutonomousSystemNumber: 1}}, companion: &fakeMMDBReader{err: sentinelErr}}, want: sentinelErr},
		{name: "empty result", src: &mmdbSource{db: &fakeMMDBReader{}}, want: ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.src.Lookup(context.Background(), testAddr)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("Lookup() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("Lookup() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestMMDBSourceClose(t *testing.T) {
	errDB := errors.New("db close")
	errCompanion := errors.New("companion close")
	db := &fakeMMDBReader{closeErr: errDB}
	companion := &fakeMMDBReader{closeErr: errCompanion}
	err := (&mmdbSource{db: db, companion: companion}).Close()
	if !errors.Is(err, errDB) || !errors.Is(err, errCompanion) {
		t.Fatalf("Close() error = %v, want both close errors", err)
	}
	if !db.closed || !companion.closed {
		t.Fatalf("closed flags = %v/%v, want true/true", db.closed, companion.closed)
	}
}

func TestIPDBSourceLookup(t *testing.T) {
	tests := []struct {
		name string
		info *ipdb.CityInfo
		asn  uint32
	}{
		{
			name: "asn info",
			info: &ipdb.CityInfo{CountryCode: "CN", CountryName: "China", RegionName: "Beijing", CityName: "Haidian", IspDomain: "ChinaNet", ASNInfo: []ipdb.ASNInfo{{ASN: 4134}}},
			asn:  4134,
		},
		{
			name: "asn string",
			info: &ipdb.CityInfo{CountryCode: "US", ASN: "AS13335"},
			asn:  13335,
		},
		{
			name: "negative asn info ignored",
			info: &ipdb.CityInfo{CountryCode: "US", ASNInfo: []ipdb.ASNInfo{{ASN: -1}}},
			asn:  0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := &fakeIPDBReader{info: tt.info}
			src := &ipdbSource{name: "ipdb", db: reader, lang: "EN"}
			result, err := src.Lookup(context.Background(), testAddr)
			if err != nil {
				t.Fatalf("Lookup() error: %v", err)
			}
			if result.ASN != tt.asn {
				t.Fatalf("ASN = %d, want %d", result.ASN, tt.asn)
			}
			if reader.addr != testAddr.String() || reader.lang != "EN" {
				t.Fatalf("FindInfo called with %q/%q", reader.addr, reader.lang)
			}
		})
	}
}

func TestIPDBSourceLookupErrors(t *testing.T) {
	sentinelErr := errors.New("ipdb failed")
	tests := []struct {
		name string
		src  *ipdbSource
		want error
	}{
		{name: "lookup error", src: &ipdbSource{db: &fakeIPDBReader{err: sentinelErr}, lang: "EN"}, want: sentinelErr},
		{name: "data missing", src: &ipdbSource{db: &fakeIPDBReader{err: ipdb.ErrDataNotExists}, lang: "EN"}, want: ErrNotFound},
		{name: "empty result", src: &ipdbSource{db: &fakeIPDBReader{info: &ipdb.CityInfo{}}, lang: "EN"}, want: ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.src.Lookup(context.Background(), testAddr)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("Lookup() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("Lookup() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestIP2LocationSourceLookup(t *testing.T) {
	reader := &fakeIP2LocationReader{record: ip2loc.IP2Locationrecord{
		Country_short: "CN",
		Country_long:  "China",
		Region:        "Beijing",
		City:          "Haidian",
		Isp:           "ChinaNet",
		Asn:           "AS4134",
	}}
	src := &ip2locationSource{name: "ip2location", db: reader}

	result, err := src.Lookup(context.Background(), testAddr)
	if err != nil {
		t.Fatalf("Lookup() error: %v", err)
	}
	if result.CountryCode != "CN" || result.ASN != 4134 {
		t.Fatalf("result = %#v", result)
	}
	if reader.addr != testAddr.String() {
		t.Fatalf("Get_all called with %q", reader.addr)
	}
	if err := src.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	if !reader.closed {
		t.Fatal("reader was not closed")
	}
}

func TestIP2LocationSourceLookupErrors(t *testing.T) {
	sentinelErr := errors.New("ip2location failed")
	tests := []struct {
		name string
		src  *ip2locationSource
		want error
	}{
		{name: "lookup error", src: &ip2locationSource{db: &fakeIP2LocationReader{err: sentinelErr}}, want: sentinelErr},
		{name: "empty result", src: &ip2locationSource{db: &fakeIP2LocationReader{}}, want: ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.src.Lookup(context.Background(), testAddr)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("Lookup() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("Lookup() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestXDBSourceLookup(t *testing.T) {
	reader := &fakeXDBSearcher{info: "China|Beijing|Haidian|ChinaNet|CN"}
	src := &xdbSource{name: "xdb", searcher: reader}

	result, err := src.Lookup(context.Background(), testAddr)
	if err != nil {
		t.Fatalf("Lookup() error: %v", err)
	}
	if result.Country != "China" || result.Province != "Beijing" || result.City != "Haidian" || result.Organization != "ChinaNet" || result.CountryCode != "CN" {
		t.Fatalf("result = %#v", result)
	}
	if reader.ip != testAddr.String() {
		t.Fatalf("Search called with %v", reader.ip)
	}
	if err := src.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	if !reader.closed {
		t.Fatal("searcher was not closed")
	}
}

func TestXDBSourceLookupErrors(t *testing.T) {
	sentinelErr := errors.New("xdb failed")
	tests := []struct {
		name    string
		src     *xdbSource
		wantErr string
	}{
		{name: "lookup error", src: &xdbSource{searcher: &fakeXDBSearcher{err: sentinelErr}}, wantErr: sentinelErr.Error()},
		{name: "empty result", src: &xdbSource{searcher: &fakeXDBSearcher{}}, wantErr: ErrNotFound.Error()},
		{name: "unexpected format", src: &xdbSource{searcher: &fakeXDBSearcher{info: "too|short"}}, wantErr: "unexpected xdb record format"},
		{name: "empty fields", src: &xdbSource{searcher: &fakeXDBSearcher{info: "0|0|0|0|0"}}, wantErr: ErrNotFound.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.src.Lookup(context.Background(), testAddr)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Lookup() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Lookup() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

// TestMMDBSourceUnmapsIPv4MappedIPv6 pins that mmdb unmaps before the lookup.
// maxminddb takes a netip.Addr and treats a mapped address as IPv6, so it rejects
// one against an IPv4-only database. The string-based sources (ipdb, xdb,
// ip2location) need no unmap: their readers normalize through net.ParseIP().To4().
func TestMMDBSourceUnmapsIPv4MappedIPv6(t *testing.T) {
	db := &fakeMMDBReader{}
	db.record.Country.ISOCode = "US"

	if _, err := (&mmdbSource{name: "mmdb", db: db}).Lookup(context.Background(), netip.MustParseAddr("::ffff:1.2.3.4")); err != nil {
		t.Fatalf("Lookup() error: %v", err)
	}
	if want := netip.MustParseAddr("1.2.3.4"); db.ip != want {
		t.Fatalf("reader IP = %v, want %v", db.ip, want)
	}
}

// mmdbFixture is a minimal MaxMind DB that answers every IPv4 address with
// country iso_code "US". The CLI module has the fuller builders in
// cmd/ipgeo/internal/testdb, which this module cannot import.
func mmdbFixture() []byte {
	const dataPointer = 1 + 16 // node 0's children point at data offset 0
	b := []byte{0, 0, dataPointer, 0, 0, dataPointer}
	b = append(b, make([]byte, 16)...) // data section separator
	str := func(s string) { b = append(b, byte(2<<5|len(s))); b = append(b, s...) }
	b = append(b, 0xE1)
	str("country")
	b = append(b, 0xE1)
	str("iso_code")
	str("US")
	b = append(b, "\xAB\xCD\xEFMaxMind.com"...)
	b = append(b, 0xE9) // metadata map, 9 entries
	str("binary_format_major_version")
	b = append(b, 0xA2, 0x00, 0x02)
	str("binary_format_minor_version")
	b = append(b, 0xA0)
	str("build_epoch")
	b = append(b, 0xC0)
	str("database_type")
	str("test")
	str("description")
	b = append(b, 0xE1)
	str("en")
	str("t")
	str("ip_version")
	b = append(b, 0xA2, 0x00, 0x04)
	str("languages")
	b = append(b, 0x01, 0x04)
	str("en")
	str("node_count")
	b = append(b, 0xA2, 0x00, 0x01)
	str("record_size")
	b = append(b, 0xA2, 0x00, 0x18)
	return b
}

// TestMMDBFileLookupUsesRealReader exercises the mmdbFile adapter against a real
// maxminddb reader. Every other test injects a fake, so without this the adapter
// and the v2 open+decode path are untested here.
func TestMMDBFileLookupUsesRealReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.mmdb")
	if err := os.WriteFile(path, mmdbFixture(), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	db, err := openMaxMindDB(path)
	if err != nil {
		t.Fatalf("openMaxMindDB() error: %v", err)
	}
	defer func() { _ = db.Close() }()

	var record cityRecord
	if err := db.Lookup(netip.MustParseAddr("1.1.1.1")).Decode(&record); err != nil {
		t.Fatalf("Lookup().Decode() error: %v", err)
	}
	if record.Country.ISOCode != "US" {
		t.Fatalf("ISO code = %q, want US", record.Country.ISOCode)
	}
}

type fakeMMDBReader struct {
	record   cityRecord
	ip       netip.Addr
	err      error
	closeErr error
	closed   bool
}

func (r *fakeMMDBReader) Lookup(ip netip.Addr) mmdbResult {
	r.ip = ip
	return fakeMMDBResult{record: r.record, err: r.err}
}

func (r *fakeMMDBReader) Close() error {
	r.closed = true
	return r.closeErr
}

// fakeMMDBResult mirrors maxminddb's Result: the error surfaces on Decode, not on
// Lookup, so a fake that reported it earlier would test the wrong contract.
type fakeMMDBResult struct {
	record cityRecord
	err    error
}

func (r fakeMMDBResult) Decode(v any) error {
	if r.err != nil {
		return r.err
	}
	*v.(*cityRecord) = r.record
	return nil
}

type fakeIPDBReader struct {
	info  *ipdb.CityInfo
	err   error
	addr  string
	lang  string
	langs []string
}

func (r *fakeIPDBReader) FindInfo(addr, language string) (*ipdb.CityInfo, error) {
	r.addr, r.lang = addr, language
	if r.err != nil {
		return nil, r.err
	}
	return r.info, nil
}

func (r *fakeIPDBReader) Languages() []string { return r.langs }

type fakeIP2LocationReader struct {
	record ip2loc.IP2Locationrecord
	err    error
	addr   string
	closed bool
}

func (r *fakeIP2LocationReader) Get_all(ipaddress string) (ip2loc.IP2Locationrecord, error) {
	r.addr = ipaddress
	if r.err != nil {
		return ip2loc.IP2Locationrecord{}, r.err
	}
	return r.record, nil
}

func (r *fakeIP2LocationReader) Close() { r.closed = true }

type fakeXDBSearcher struct {
	info   string
	err    error
	ip     any
	closed bool
}

func (s *fakeXDBSearcher) Search(ip any) (string, error) {
	s.ip = ip
	if s.err != nil {
		return "", s.err
	}
	return s.info, nil
}

func (s *fakeXDBSearcher) Close() { s.closed = true }
