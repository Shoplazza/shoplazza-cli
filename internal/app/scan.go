package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// scanExtToml is the subset of shoplazza.extension.toml the scanner reads.
type scanExtToml struct {
	ID      string `toml:"id"`
	Name    string `toml:"name"`
	Type    string `toml:"type"`
	Version string `toml:"version"`
	// MetafieldsQuery is the function extension's declared metafield reads
	// ([[metafields_query]] blocks); empty for theme/checkout extensions.
	MetafieldsQuery []MetafieldsQueryItem `toml:"metafields_query"`
}

// v1ExtConfig is the subset of the legacy v1 extension.config.json the scanner
// reads as a fallback when no v2 toml is present.
type v1ExtConfig struct {
	ExtensionID   string `json:"extensionId"`
	AppID         string `json:"appId"`
	ExtensionName string `json:"extensionName"`
	Version       string `json:"version"`
	Type          string `json:"type"`
}

// ScanLocalExtensions reads <root>/extensions/*/shoplazza.extension.toml and
// returns one LocalExt per subdir that has an extension toml. A missing
// extensions/ dir is tolerated (returns nil, nil), and subdirs WITHOUT a toml
// are skipped (not extension dirs). A toml that exists but fails to decode is a
// validation error — silently skipping it would make deploy/dev quietly ignore
// the extension.
func ScanLocalExtensions(root string) ([]LocalExt, *output.ExitError) {
	dir := filepath.Join(root, project.ExtensionsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, output.ErrInternal("failed to scan extensions: %v", err)
	}
	var out []LocalExt
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		var et scanExtToml
		_, err := toml.DecodeFile(filepath.Join(dir, e.Name(), "shoplazza.extension.toml"), &et)
		if err == nil {
			out = append(out, LocalExt{
				Dir:             e.Name(),
				Name:            et.Name,
				Type:            et.Type,
				Version:         et.Version,
				ExtensionID:     et.ID,
				MetafieldsQuery: et.MetafieldsQuery,
			})
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, output.ErrValidation("extensions/%s/shoplazza.extension.toml is malformed: %v", e.Name(), err)
		}

		// No v2 toml — fall back to the legacy v1 extension.config.json.
		v1, vErr := readV1ExtConfig(filepath.Join(dir, e.Name(), "extension.config.json"))
		if vErr != nil {
			if errors.Is(vErr, os.ErrNotExist) {
				continue // neither v2 nor v1: not an extension dir, skip
			}
			return nil, output.ErrValidation("extensions/%s/extension.config.json is malformed: %v", e.Name(), vErr)
		}
		out = append(out, LocalExt{
			Dir:         e.Name(),
			Name:        v1.ExtensionName,
			Type:        v1.Type,
			Version:     v1.Version,
			ExtensionID: v1.ExtensionID,
			AppID:       v1.AppID,
		})
	}
	if ex := validatePostPurchase(root, out); ex != nil {
		return nil, ex
	}
	return out, nil
}

// readV1ExtConfig reads a legacy v1 extension.config.json. A missing file
// returns an error satisfying os.ErrNotExist (so the caller can skip).
func readV1ExtConfig(path string) (v1ExtConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return v1ExtConfig{}, err
	}
	var c v1ExtConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return v1ExtConfig{}, err
	}
	return c, nil
}

// handlePattern is the extension-name rule the Dashboard enforces for an
// extension's identity (type + name). It is wider than the `app generate`
// rule so names of existing (v1) projects keep resolving.
var handlePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// ValidHandle reports whether name matches the server's extension-name rule.
func ValidHandle(name string) bool {
	return handlePattern.MatchString(name)
}

// ValidateLocalHandles checks that every local extension has a name and that
// no two extensions of the same type share one: the name is the extension's
// identity on the server, so a duplicate would map two directories onto one
// extension. All problems are reported together, naming the dirs. The name
// format is checked separately (HandleFormatError), only where the server
// enforces it.
func ValidateLocalHandles(locals []LocalExt) *output.ExitError {
	var problems []string
	dirsByKey := map[string][]string{}
	var keys []string
	for _, l := range locals {
		if l.Name == "" {
			problems = append(problems, fmt.Sprintf("extensions/%s: name is empty", l.Dir))
			continue
		}
		k := l.Type + "/" + l.Name
		if _, seen := dirsByKey[k]; !seen {
			keys = append(keys, k)
		}
		dirsByKey[k] = append(dirsByKey[k], "extensions/"+l.Dir)
	}
	for _, k := range keys {
		if dirs := dirsByKey[k]; len(dirs) > 1 {
			typ, name, _ := strings.Cut(k, "/")
			sort.Strings(dirs)
			problems = append(problems, fmt.Sprintf("%s extension name %q is used by %s", typ, name, strings.Join(dirs, " and ")))
		}
	}
	return invalidNames(problems)
}

// HandleFormatError reports every non-empty local extension name that does
// not match the server's identity rule, or nil. Only Dashboards with
// extensions/resolve enforce the rule; older ones accept any name.
func HandleFormatError(locals []LocalExt) *output.ExitError {
	var problems []string
	for _, l := range locals {
		if l.Name != "" && !handlePattern.MatchString(l.Name) {
			problems = append(problems, fmt.Sprintf("extensions/%s: name %q must match %s", l.Dir, l.Name, handlePattern))
		}
	}
	return invalidNames(problems)
}

func invalidNames(problems []string) *output.ExitError {
	if len(problems) == 0 {
		return nil
	}
	return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
		"invalid extension names: "+strings.Join(problems, "; "),
		"give each extension a unique `name` in its shoplazza.extension.toml; the name identifies the extension, so renaming it creates a new one")
}
