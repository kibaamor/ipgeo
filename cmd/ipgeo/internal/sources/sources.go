// Package sources maps configured source entries to readers and files.
package sources

import (
	"fmt"

	"github.com/kibaamor/ipgeo"
)

// sourceTypeReader describes how one configured type is opened. The facts live
// together because readiness and construction must agree about which file the
// lookup path opens.
type sourceTypeReader struct {
	build func(name, path, companionPath string) ipgeo.SourceCreator
	// readsCompanion is true when build passes companionPath to the reader.
	readsCompanion bool
	// opensShallowly is true when the reader accepts a file whose data section is
	// unreachable, so a successful open does not prove the file can answer.
	//
	// Only ip2location is like this: it reads the 64-byte header, never compares the
	// declared size against the real one, and then fails every lookup with "readat
	// ...: negative offset". The other three walk structure a truncated file cannot
	// satisfy.
	opensShallowly bool
}

var sourceTypes = map[string]sourceTypeReader{
	"mmdb": {build: ipgeo.MMDB, readsCompanion: true},
	"ipdb": {build: func(name, path, _ string) ipgeo.SourceCreator { return ipgeo.IPDB(name, path) }},
	"xdb":  {build: ipgeo.XDB, readsCompanion: true},
	"ip2location": {
		build:          func(name, path, _ string) ipgeo.SourceCreator { return ipgeo.IP2Location(name, path) },
		opensShallowly: true,
	},
}

// cacheMaxEntries bounds the per-source lookup cache. The bound keeps a full
// cache in the tens of megabytes; the cache is created per configured source.
const cacheMaxEntries = 65536

// Entry is one configured source as it appears in the YAML config.
type Entry struct {
	Name              string   `yaml:"name"`
	Type              string   `yaml:"type"`
	URLs              []string `yaml:"urls"`
	Filename          string   `yaml:"filename"`
	CompanionURLs     []string `yaml:"companion_urls,omitempty"`
	CompanionFilename string   `yaml:"companion_filename,omitempty"`
}

type File struct {
	// Name is the display name: the source's name, plus " (companion)" for a
	// companion. It is for humans and is not unique, so code that must attribute a
	// file to its source uses SourceName.
	Name string
	// SourceName is the configured name of the source this file came from, identical
	// for a source's primary and companion files.
	SourceName string
	Type       string
	Path       string
	URLs       []string
	// Companion marks a file configured through companion_filename. An xdb source
	// opens the primary as the IPv4 slot and the companion as the IPv6 slot purely
	// by config position, so code that opens one file in isolation must know which
	// side it is on; the filename cannot say.
	Companion bool
	// UsedForLookup reports whether the reader the lookup path builds for this
	// source opens this file. It is true for every primary file, and for a companion
	// only when the type's reader reads companion_filename.
	UsedForLookup bool
}

// Descriptor is the information `ipgeo info` prints for one source.
type Descriptor struct {
	Name      string
	Type      string
	File      string
	Path      string
	Companion *CompanionDescriptor
}

// CompanionDescriptor describes a source's companion file.
type CompanionDescriptor struct {
	File string
	Path string
}

// IsSupportedType reports whether sourceType has a reader.
func IsSupportedType(sourceType string) bool {
	_, ok := sourceTypes[sourceType]
	return ok
}

// Select returns all entries, or just the one named sourceName. It returns an
// error when sourceName does not match any entry.
func Select(entries []Entry, sourceName string) ([]Entry, error) {
	if sourceName == "" {
		return entries, nil
	}
	for _, source := range entries {
		if source.Name == sourceName {
			return []Entry{source}, nil
		}
	}
	return nil, fmt.Errorf("source %q not found; run 'ipgeo info' to list available sources", sourceName)
}

// Creators builds the decorated creator for each entry.
func Creators(entries []Entry, sourcePath func(string) string) ([]ipgeo.SourceCreator, error) {
	creators := make([]ipgeo.SourceCreator, 0, len(entries))
	for _, entry := range entries {
		creator, err := Creator(entry, sourcePath)
		if err != nil {
			return nil, err
		}
		creators = append(creators, creator)
	}
	return creators, nil
}

// Creator builds the decorated creator for one entry.
func Creator(entry Entry, sourcePath func(string) string) (ipgeo.SourceCreator, error) {
	creator, err := baseCreator(entry, sourcePath)
	if err != nil {
		return ipgeo.SourceCreator{}, err
	}
	return decorate(creator), nil
}

// baseCreator builds the undecorated creator for an entry's type. It is a variable
// so a test can substitute a source it controls and still exercise the decorator
// chain that Creator applies.
var baseCreator = func(entry Entry, sourcePath func(string) string) (ipgeo.SourceCreator, error) {
	path := sourcePath(entry.Filename)
	companionPath := ""
	if entry.CompanionFilename != "" {
		companionPath = sourcePath(entry.CompanionFilename)
	}
	creator, err := CreatorForType(entry.Type, entry.Name, path, companionPath)
	if err != nil {
		return ipgeo.SourceCreator{}, fmt.Errorf("configure source %s: %w", entry.Name, err)
	}
	return creator, nil
}

// CreatorForFile builds the undecorated creator that opens exactly one file of a
// source, in the slot the lookup path uses for that file.
//
// Only xdb gives a companion its own slot; every other type's companion is an
// independent database of the same kind and is opened as a primary. This is a
// different question from whether lookups need the file at all: File.UsedForLookup.
func CreatorForFile(sourceType, name, path string, companion bool) (ipgeo.SourceCreator, error) {
	if companion && sourceType == "xdb" {
		return CreatorForType(sourceType, name, "", path)
	}
	return CreatorForType(sourceType, name, path, "")
}

// CreatorForType maps a configured source type to the reader that opens it. It is
// the single definition of that mapping, shared by the lookup path and download
// validation, so a type cannot be opened one way for one and another way for the
// other.
//
// An xdb source takes two files: path is the IPv4 slot, companionPath the IPv6
// slot. A caller validating one file in isolation leaves the other path empty.
func CreatorForType(sourceType, name, path, companionPath string) (ipgeo.SourceCreator, error) {
	reader, ok := sourceTypes[sourceType]
	if !ok {
		return ipgeo.SourceCreator{}, fmt.Errorf("unknown source type: %s", sourceType)
	}
	return reader.build(name, path, companionPath), nil
}

// decorate applies the CLI's lookup policy: a result cache, and no concurrency
// deduplication, because clirun.streamInput resolves one address at a time.
// ipgeo.Singleflight remains available for library callers.
func decorate(creator ipgeo.SourceCreator) ipgeo.SourceCreator {
	return creator.Decorate(ipgeo.Cache(cacheMaxEntries, 0, 0))
}

// Files lists every file the configured entries manage, with the metadata that
// readiness and download checks need.
func Files(entries []Entry, sourcePath func(string) string) []File {
	var files []File
	for _, source := range entries {
		files = append(files, File{
			Name:          source.Name,
			SourceName:    source.Name,
			Type:          source.Type,
			Path:          sourcePath(source.Filename),
			URLs:          source.URLs,
			UsedForLookup: true,
		})
		if source.CompanionFilename != "" && len(source.CompanionURLs) > 0 {
			files = append(files, File{
				Name:       source.Name + " (companion)",
				SourceName: source.Name,
				Type:       source.Type,
				Path:       sourcePath(source.CompanionFilename),
				URLs:       source.CompanionURLs,
				Companion:  true,
				// The companion is required only when the type's reader reads it:
				// otherwise it could disable a working source.
				UsedForLookup: ReaderReadsCompanion(source.Type),
			})
		}
	}
	return files
}

// ReaderReadsCompanion reports whether the reader for sourceType opens
// companion_filename.
func ReaderReadsCompanion(sourceType string) bool {
	return sourceTypes[sourceType].readsCompanion
}

// ReaderOpensShallowly reports whether opening a file of sourceType proves it can
// answer. A caller that must know the file works has to query it after opening.
func ReaderOpensShallowly(sourceType string) bool {
	return sourceTypes[sourceType].opensShallowly
}

// Describe returns the display information for each configured entry.
func Describe(entries []Entry, sourcePath func(string) string) []Descriptor {
	descriptors := make([]Descriptor, 0, len(entries))
	for _, source := range entries {
		descriptor := Descriptor{
			Name: source.Name,
			Type: source.Type,
			File: source.Filename,
			Path: sourcePath(source.Filename),
		}
		if source.CompanionFilename != "" {
			descriptor.Companion = &CompanionDescriptor{
				File: source.CompanionFilename,
				Path: sourcePath(source.CompanionFilename),
			}
		}
		descriptors = append(descriptors, descriptor)
	}
	return descriptors
}
