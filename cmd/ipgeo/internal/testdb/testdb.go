// Package testdb builds the smallest files each supported reader accepts, so tests
// can exercise the real readers instead of stubbing them.
//
// Every builder returns bytes for a file the reader opens *and can answer from*.
// Opening is not enough: a file that opens but fails every lookup would let a test
// prove the wrong thing.
package testdb

import (
	"encoding/binary"
	"encoding/json"
)

// MMDB returns a minimal MaxMind DB file that answers every IPv4 address with
// {"country": {"iso_code": "US"}}.
func MMDB() []byte {
	var b []byte

	// Search tree: nodeCount(1) * recordSize(24) / 4 = 6 bytes, then the 16-byte
	// data section separator.
	//
	// A record value greater than nodeCount is a data pointer, and maxminddb computes
	// pointer-nodeCount-dataSectionSeparatorSize, so offset 0 is pointer 17 (1 + 16).
	const dataPointer = 1 + 16
	b = append(b, 0, 0, dataPointer) // node 0 left
	b = append(b, 0, 0, dataPointer) // node 0 right
	b = append(b, make([]byte, 16)...)

	// Data section, offset 0. Strings below 29 bytes encode as a single control byte.
	str := func(s string) { b = append(b, byte(2<<5|len(s))); b = append(b, s...) }
	b = append(b, 0xE1) // map, 1 entry
	str("country")
	b = append(b, 0xE1) // nested map, 1 entry
	str("iso_code")
	str("US")

	b = append(b, []byte("\xAB\xCD\xEFMaxMind.com")...)

	// Metadata map with nine entries.
	b = append(b, 0xE9) // map, 9 entries
	str("binary_format_major_version")
	b = append(b, 0xA2, 0x00, 0x02)
	str("binary_format_minor_version")
	b = append(b, 0xA0)
	str("build_epoch")
	b = append(b, 0xC0)
	str("database_type")
	str("test")
	str("description")
	b = append(b, 0xE1) // map, 1 entry
	str("en")
	str("t")
	str("ip_version")
	b = append(b, 0xA2, 0x00, 0x04)
	str("languages")
	b = append(b, 0x01, 0x04) // extended type 11 (slice), one element
	str("en")
	str("node_count")
	b = append(b, 0xA2, 0x00, 0x01)
	str("record_size")
	b = append(b, 0xA2, 0x00, 0x18) // 24
	return b
}

const (
	xdbHeaderInfoLength = 256
	xdbVectorIndexSize  = 256 * 256 * 8
)

// XDB returns a minimal ip2region xdb file for the given IP version (4 or 6).
func XDB(ipVersion int) []byte {
	b := make([]byte, xdbHeaderInfoLength)
	binary.LittleEndian.PutUint16(b[0:], 3) // structure version 3.0
	binary.LittleEndian.PutUint16(b[2:], 1) // index policy: vector index
	binary.LittleEndian.PutUint16(b[16:], uint16(ipVersion))
	binary.LittleEndian.PutUint16(b[18:], 4) // runtime pointer bytes
	// The reader rejects a file whose size is <= header+vector index, so pad one
	// byte past the minimum.
	return append(b, make([]byte, xdbVectorIndexSize+1)...)
}

// IPDB returns a minimal IPIP.net ipdb file.
//
// ip_version is a bitmask, not a version number: ipdb-go tests it with
// `meta.IPVersion & 0x01` for IPv4 and `& 0x02` for IPv6. A value of 4 sets neither
// bit, so the file would open and then fail every lookup with "IPv4 not support".
func IPDB() []byte {
	const dataSize = 1024
	meta, err := json.Marshal(map[string]any{
		"build":      1700000000,
		"ip_version": ipdbIPv4,
		"languages":  map[string]int{"CN": 1},
		"fields":     []string{"country_name"},
		"node_count": 1,
		"total_size": dataSize,
	})
	if err != nil {
		panic("testdb: marshal ipdb metadata: " + err.Error())
	}

	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(meta)))
	b := append(length[:], meta...)
	return append(b, make([]byte, dataSize)...)
}

// ipdbIPv4 is the ipdb-go bitmask bit for IPv4 support. The library does not export
// the mask in a form a fixture can embed.
const ipdbIPv4 = 1

// IP2Location returns a minimal IP2Location BIN file that answers every IPv4 address
// with country code "US". The layout is a DB1 file: a 64-byte header, one IPv4 row of
// three columns (ipFrom, country_short, country_long), then the string data the row
// points at.
//
// Two reader quirks shape the offsets: `read_row` reads from `pos-1`, so the row's
// address field is the data offset plus one; and country_long is read at
// country_short's pointer + 3, so the long name must start exactly three bytes after
// the short one.
func IP2Location() []byte {
	const (
		dataOffset = 64
		shortStr   = 128
		longStr    = shortStr + 3 // read at shortStr's pointer + 3
		size       = 192
	)

	b := make([]byte, size)

	// Header. Multi-byte fields are little-endian, matching readuint32_row.
	b[0] = 1                                           // database type 1 (DB1)
	b[1] = 3                                           // column count: ipFrom, country_short, country_long
	b[2] = 25                                          // year (2025)
	b[3] = 1                                           // month
	b[4] = 1                                           // day
	binary.LittleEndian.PutUint32(b[5:], 1)            // IPv4 row count
	binary.LittleEndian.PutUint32(b[9:], dataOffset+1) // IPv4 data address
	binary.LittleEndian.PutUint32(b[13:], 0)           // IPv6 row count
	binary.LittleEndian.PutUint32(b[17:], 0)           // IPv6 data address
	binary.LittleEndian.PutUint32(b[21:], 0)           // IPv4 index address: 0 = no index
	binary.LittleEndian.PutUint32(b[25:], 0)           // IPv6 index address
	b[29] = 1                                          // product code: required for databases newer than 2020
	b[30] = 1                                          // product type
	binary.LittleEndian.PutUint32(b[31:], size)        // declared file size

	// One IPv4 row covering the whole address space, followed by the next row's
	// ipFrom, which the reader uses as this row's ipTo.
	binary.LittleEndian.PutUint32(b[dataOffset:], 0)             // ipFrom
	binary.LittleEndian.PutUint32(b[dataOffset+4:], shortStr)    // country_short pointer
	binary.LittleEndian.PutUint32(b[dataOffset+8:], longStr)     // country_long pointer
	binary.LittleEndian.PutUint32(b[dataOffset+12:], 0xFFFFFFFF) // ipTo

	// String data: a length byte followed by the bytes.
	b[shortStr] = 2
	copy(b[shortStr+1:], "US")
	b[longStr] = 13
	copy(b[longStr+1:], "United States")

	return b
}
