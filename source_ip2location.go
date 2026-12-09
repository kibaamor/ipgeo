package ipgeo

import (
	"context"
	"net/netip"
	"strings"
	"sync"

	ip2loc "github.com/ip2location/ip2location-go/v9"
)

type ip2locationSource struct {
	name string
	db   ip2locationReader
}

type ip2locationReader interface {
	Get_all(ipaddress string) (ip2loc.IP2Locationrecord, error)
	Close()
}

var openIP2LocationDB = func(path string) (ip2locationReader, error) {
	return ip2loc.OpenDB(path)
}

// ip2locationOpenMu serializes calls into the ip2location library's constructor.
//
// ip2loc.OpenDBWithReader writes package-level state on every call (the
// max_ipv6_range, 6to4, and teredo bounds in ip2location-go v9.8.0). The values
// are constants, so lookups stay correct, but two unsynchronized writes are still
// a data race that `-race` reports.
// The CLI opens files one per goroutine during download validation, so this is the
// narrowest place that makes the constructor safe.
var ip2locationOpenMu sync.Mutex

func openIP2Location(name, path string) (Source, error) {
	ip2locationOpenMu.Lock()
	db, err := openIP2LocationDB(path)
	ip2locationOpenMu.Unlock()
	if err != nil {
		return nil, err
	}
	return &ip2locationSource{name: name, db: db}, nil
}

func (s *ip2locationSource) Name() string { return s.name }

func (s *ip2locationSource) Close() error {
	s.db.Close()
	return nil
}

// cleanIP2LocationField drops the placeholders IP2Location writes for fields the
// BIN edition does not carry ("This parameter..." and sample-database text) and
// the "-" it uses for "no data", so they do not become result values.
func cleanIP2LocationField(s string) string {
	if s == "-" || s == "" ||
		strings.HasPrefix(s, "This parameter") ||
		strings.HasPrefix(s, "This is a sample") {
		return ""
	}
	return s
}

func (s *ip2locationSource) Lookup(_ context.Context, addr netip.Addr) (Result, error) {
	rec, err := s.db.Get_all(addr.String())
	if err != nil {
		return Result{}, err
	}

	result := Result{
		CountryCode:  cleanIP2LocationField(rec.Country_short),
		Country:      cleanIP2LocationField(rec.Country_long),
		Province:     cleanIP2LocationField(rec.Region),
		City:         cleanIP2LocationField(rec.City),
		Organization: cleanIP2LocationField(rec.Isp),
	}
	if asnStr := cleanIP2LocationField(rec.Asn); asnStr != "" {
		result.ASN = parseASN(asnStr)
	}

	return finalize(s.name, addr, result)
}
