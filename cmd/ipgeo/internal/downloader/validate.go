package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/kibaamor/ipgeo"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/sources"
)

// Slot says which part of a multi-file source a single file occupies. Only xdb
// uses it: it keeps IPv4 and IPv6 in separate files, opened as the primary and
// companion respectively.
type Slot int

const (
	// SlotPrimary is the main file of a source.
	SlotPrimary Slot = iota
	// SlotCompanion is the file configured through companion_filename.
	SlotCompanion
)

// ValidateFileSlot opens path with the reader for sourceType to prove it is a
// usable database, then closes it. name is the configured filename, used only for
// error messages. An empty sourceType skips validation.
//
// The slot is explicit because an xdb file's IP version comes from config position,
// not from its name, so every caller must say which side of the source the file is
// on.
func ValidateFileSlot(ctx context.Context, sourceType string, slot Slot, path, name string) error {
	if sourceType == "" {
		return nil
	}

	creator, err := validatorCreator(sourceType, slot, path)
	if err != nil {
		return fmt.Errorf("%s is not usable: %w", name, err)
	}

	src, err := creator.Create()
	if err != nil {
		return fmt.Errorf("%s is not a valid %s database: %w", name, sourceType, err)
	}

	// Close exactly once on every path: an xdb source's Close closes a channel, so a
	// second call panics.
	if err := probeLookup(ctx, sourceType, src); err != nil {
		_ = src.Close()
		return fmt.Errorf("%s is not a valid %s database: %w", name, sourceType, err)
	}
	return src.Close()
}

// probeLookup asks a shallow reader for one record, to prove the file it opened can be
// searched rather than merely parsed. A miss counts as success: the probe asks whether
// the reader can reach the data section, not whether the address has a record.
//
// The address is IPv4 because maxminddb and ipdb-go reject a family the database does
// not carry. Only ip2location reaches here, and it does not gate on family.
func probeLookup(ctx context.Context, sourceType string, src ipgeo.Source) error {
	if !sources.ReaderOpensShallowly(sourceType) {
		return nil
	}
	_, err := src.Lookup(ctx, probeAddr)
	if err != nil && !errors.Is(err, ipgeo.ErrNotFound) {
		return err
	}
	return nil
}

// probeAddr is TEST-NET-1, which is never routed and never carries a real record.
var probeAddr = netip.MustParseAddr("192.0.2.1")

// validatorCreator builds a source that opens path as the given type, delegating the
// type->reader mapping to sources.CreatorForType so validation and lookup cannot
// disagree about what a type means.
func validatorCreator(sourceType string, slot Slot, path string) (ipgeo.SourceCreator, error) {
	return sources.CreatorForFile(sourceType, "validate", path, slot == SlotCompanion)
}
