package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/fsx"
)

// Spec provenance values reported by SpecSource.
const (
	SourceEmbedded = "embedded"
	SourceCached   = "cached"
)

// canonicalRevision is the only accepted generated_at form: UTC, second
// precision, Z suffix — so lexical order equals chronological order.
var canonicalRevision = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

// IsCanonicalRevision reports whether rev is in the canonical UTC form.
func IsCanonicalRevision(rev string) bool {
	return canonicalRevision.MatchString(rev)
}

// CacheDir returns the directory holding downloaded metadata. It follows
// SHOPLAZZA_CLI_CONFIG_DIR because metadata differs per environment.
func CacheDir() (string, error) {
	dir, err := fsx.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "meta"), nil
}

// CachedSpecPath is the downloaded spec location (written by metasync, read
// by LoadSpec).
func CachedSpecPath() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cli_meta.json"), nil
}

type specHeader struct {
	Version     string `json:"version"`
	GeneratedAt string `json:"generated_at"`
}

// peekHeader extracts only version and generated_at; zero on any error.
func peekHeader(data []byte) specHeader {
	var h specHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return specHeader{}
	}
	return h
}

var (
	embeddedRevOnce sync.Once
	embeddedHeader  specHeader
)

func embedded() specHeader {
	embeddedRevOnce.Do(func() { embeddedHeader = peekHeader(Embedded) })
	return embeddedHeader
}

// EmbeddedRevision returns the embedded spec's generated_at, memoized.
func EmbeddedRevision() string { return embedded().GeneratedAt }

// EmbeddedVersion returns the embedded spec's API version, memoized.
func EmbeddedVersion() string { return embedded().Version }

// SameAPIVersion reports whether a spec of version v may replace the embedded
// spec; any version may when the embedded spec is unreadable.
func SameAPIVersion(v string) bool {
	ev := EmbeddedVersion()
	return ev == "" || v == ev
}

// ParseSpec unmarshals and validates a downloaded spec. It is the single
// definition of a usable remote spec, shared by the download and load paths.
func ParseSpec(data []byte) (*Spec, error) {
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	if spec.Version == "" {
		return nil, errors.New("registry: spec missing version")
	}
	if !IsCanonicalRevision(spec.GeneratedAt) {
		return nil, fmt.Errorf("registry: non-canonical generated_at %q", spec.GeneratedAt)
	}
	if len(spec.Modules) == 0 {
		return nil, errors.New("registry: spec has no modules")
	}
	seen := make(map[string]bool, len(spec.Modules))
	for _, m := range spec.Modules {
		if m.Name == "" || seen[m.Name] {
			return nil, fmt.Errorf("registry: empty or duplicate module name %q", m.Name)
		}
		seen[m.Name] = true
	}
	return &spec, nil
}

// NewestLocalRevision returns the generated_at of the newest locally usable
// spec; an invalid cache file never counts, so it can't block its own repair.
func NewestLocalRevision() string {
	if cached := loadCachedSpec(); cached != nil {
		return cached.GeneratedAt
	}
	return EmbeddedRevision()
}

// loadCachedSpec returns the downloaded spec when it is valid, of the embedded
// API version and strictly newer than the embedded one; nil otherwise. The file is never deleted on
// failure — a later refresh overwrites it.
func loadCachedSpec() *Spec {
	path, err := CachedSpecPath()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if h := peekHeader(data); h.GeneratedAt <= EmbeddedRevision() || !SameAPIVersion(h.Version) {
		return nil
	}
	spec, err := ParseSpec(data)
	if err != nil {
		return nil
	}
	return spec
}
