# ipgeo

[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Fkibaamor%2Fipgeo.svg?type=shield)](https://app.fossa.com/projects/git%2Bgithub.com%2Fkibaamor%2Fipgeo?ref=badge_shield)
[![Codecov](https://codecov.io/gh/kibaamor/ipgeo/branch/main/graph/badge.svg)](https://codecov.io/gh/kibaamor/ipgeo)
[![Go Reference](https://pkg.go.dev/badge/github.com/kibaamor/ipgeo.svg)](https://pkg.go.dev/github.com/kibaamor/ipgeo)

`ipgeo` resolves IPv4 and IPv6 addresses to geographic and network information.

## CLI

The `ipgeo` command reads IP addresses from arguments, files, standard input, or an interactive prompt, then annotates each address with the first matching configured source.

### Install

#### Download prebuilt binaries

Download an archive from [GitHub Releases](https://github.com/kibaamor/ipgeo/releases/latest).

Optionally, download `checksums.txt` and verify the archive:

```bash
cd path/to/downloads
sha256sum -c checksums.txt --ignore-missing
```

Extract the archive and place `ipgeo` in your `PATH`.

### Usage

```bash
ipgeo 1.1.1.1
```

Examples:

```bash
# Resolve IPs passed as arguments.
ipgeo 1.1.1.1 8.8.8.8

# Annotate IPs from a log stream.
ipgeo < input.log

# Read from and write to files.
ipgeo --input input.log --output output.log
```

The input and output files must be different. `ipgeo` rejects a run whose output
resolves to the same file as its input (including through a symlink or hard link),
because writing would truncate the input before it is read:

```text
$ ipgeo --input log.txt --output log.txt
log.txt and output log.txt are the same file: writing would truncate it; choose a different output file
```

The same applies to any file the run reads or manages: a configured source
database (primary or companion, including one `--source` did not select) and the
config file. `ipgeo` refuses to write over them, because the output is opened
before the run finishes reading them: a source database is memory-mapped, so
overwriting it crashes the run after the data is already gone. An unrelated file
under `IPGEO_HOME` is still a valid destination.

A collision with a source database adds one extra suggestion, because that is the
only one of these files `ipgeo update` can replace:

```text
$ ipgeo 1.1.1.1 --output city.mmdb
/home/you/.config/ipgeo/city.mmdb and output city.mmdb are the same file: writing would truncate it; choose a different output file, or run 'ipgeo update' to replace it
```

A symbolic link counts even when the file it points at does not exist yet. The
link is followed to the path the run would create, so naming a link to a source
database that has not been downloaded is rejected rather than downloading the
database and then overwriting it. On macOS and Windows, where filenames compare
case-insensitively, a difference in case is not a way around the check.

Addresses given as positional arguments take precedence over `--input`, so a file
named only by `--input` is not read. Passing the same path to `--input` and
`--output` is therefore allowed when positional arguments supply every address,
and the file becomes the output destination:

```bash
ipgeo 1.1.1.1 8.8.8.8 --input log.txt --output log.txt
```

```bash
# Query only one configured source.
ipgeo --source GeoLite2 1.1.1.1

# Emit one JSON object per matched IP.
ipgeo --json < input.log

# Show version, config, and source file status.
ipgeo info

# Refresh configured source database files.
ipgeo update
```

Useful flags: `-j/--json`, `-s/--source`, `-i/--input`, `-o/--output`, `-h/--help`.

### Configuration

On first run, `ipgeo` writes a default config to `$IPGEO_HOME/config.yaml`; if `IPGEO_HOME` is unset, it uses `~/.config/ipgeo/config.yaml`.
The default config includes these sources:

- `ip2region` (`xdb`) with separate IPv4 and IPv6 files.
- `GeoLite2` (`mmdb`) with a companion ASN database.
- `DBIPCityLite` (`mmdb`).

Source files are stored under `IPGEO_HOME`. Relative filenames are resolved under `IPGEO_HOME`, and paths that resolve outside that directory are rejected.

`companion_filename` is only read by the `xdb` and `mmdb` types, where it holds the IPv6 half of an ip2region source or the ASN database queried alongside a MaxMind city database. The other two types accept the field but never open the file for lookups, so setting it there buys nothing: a missing or broken companion is reported but does not make the source unusable, and a lookup does not download it. `ipgeo update` still refreshes it.

Every downloaded source file is opened with the reader for its configured `type` before it replaces the destination. A response that is not a usable database (an HTML error page served with status 200, or a truncated transfer) is reported as a download failure, and any existing file is left in place. For `ip2location`, whose reader accepts a file on the strength of its 64-byte header alone, the file is also queried once, because opening it does not prove it can answer; without that check a truncated `.bin` would be accepted, pass `ipgeo info`, and then fail every lookup permanently.

Config files can use the public schema at [`cmd/ipgeo/doc/config.schema.json`](./cmd/ipgeo/doc/config.schema.json).

## Go Library

The Go library composes one or more geolocation sources and queries them in order.

### Install

```bash
go get github.com/kibaamor/ipgeo
```

### Usage

Build a source with `MMDB`, `IPDB`, `XDB`, `IP2Location`, or `Wrap`, decorate
it with `Singleflight` and/or `Cache`, then open a client.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/kibaamor/ipgeo"
)

func main() {
	client, err := ipgeo.Open(
		ipgeo.MMDB("GeoLite2", "GeoLite2-City.mmdb", "GeoLite2-ASN.mmdb").
			Decorate(ipgeo.Singleflight()).
			Decorate(ipgeo.Cache(1024, 0, 0)),
	)
	if err != nil {
		panic(err)
	}
	defer client.Close()

	result, err := client.Lookup(context.Background(), netip.MustParseAddr("1.1.1.1"))
	if err != nil {
		if errors.Is(err, ipgeo.ErrNotFound) {
			fmt.Println("not found")
			return
		}
		panic(err)
	}

	fmt.Println(result)
}
```

Supported built-in source constructors:

- `MMDB` for MaxMind DB files, with an optional companion MMDB.
- `IPDB` for IPIP.net IPDB files.
- `XDB` for ip2region XDB files.
- `IP2Location` for IP2Location BIN files.
- `Wrap` for custom `Source` implementations.

Built-in decorators (applied in call order; first added is innermost):

- `Singleflight` deduplicates concurrent lookups for the same address.
- `Cache` caches results (sliding TTL) and optionally errors (fixed TTL).

Lookup methods (each accepts a `context.Context` for cancellation/timeout):

- `Lookup` queries sources in order and returns the first result.
- `LookupAll` returns every result found.
- `LookupFrom` queries one named source.

When no source has a matching record, `Lookup`, `LookupAll`, and `LookupFrom`
return `ErrNotFound`; test it with `errors.Is`.

A `Client` is safe for concurrent use. `Close` is idempotent. Common failures
are exported as sentinel errors (`ErrNoSources`, `ErrDuplicateSource`,
`ErrNoUsableSources`, `ErrSourceNotConfigured`, `ErrNotFound`).

`Open` skips a creator that fails to build rather than failing as a whole: the
client starts with the sources that opened, and `Client.SkippedSources` reports
the rest. When no creator builds, `Open` returns `ErrNoUsableSources` wrapping
each cause.

## Issues

Bug reports and feature suggestions are welcome in [GitHub Issues](https://github.com/kibaamor/ipgeo/issues).

When reporting a CLI bug, please include the input that reproduces it, the expected output, the actual output, and the `ipgeo info` output.

## License

Apache License 2.0. See [LICENSE](./LICENSE).
