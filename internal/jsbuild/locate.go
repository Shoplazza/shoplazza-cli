// Package jsbuild drives the Node entries shipped in the shoplazza-cli npm
// package (scripts/jsbuild/) and installs the build tools they need.
package jsbuild

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/build"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// PkgRoot resolves the npm package root containing scripts/jsbuild/.
// Order: ① $SHOPLAZZA_CLI_PKG_ROOT (set by scripts/run.js) ② build.DevPkgRoot
// (repo path baked in by `make build`, honored only while scripts/jsbuild still
// exists there) ③ derived from an executable at <pkgRoot>/bin/shoplazza.
func PkgRoot() (string, error) {
	if env := os.Getenv("SHOPLAZZA_CLI_PKG_ROOT"); env != "" {
		return env, nil
	}
	if root := build.DevPkgRoot; root != "" {
		if st, err := os.Stat(filepath.Join(root, "scripts", "jsbuild")); err == nil && st.IsDir() {
			return root, nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return derivePkgRoot(exe), nil
}

// derivePkgRoot maps <pkgRoot>/bin/shoplazza → <pkgRoot> (two dirs up).
func derivePkgRoot(exePath string) string {
	return filepath.Dir(filepath.Dir(exePath))
}

// BuildEntryPath returns the build entry in the directory EnsureToolchain returned.
func BuildEntryPath(entries string) string {
	return filepath.Join(entries, "index.js")
}

// DevEntryPath returns the dev server entry in the directory EnsureToolchain returned.
func DevEntryPath(entries string) string {
	return filepath.Join(entries, "dev", "index.js")
}

// NodePath returns the absolute path to the `node` binary, or a type=validation
// error with an install hint if Node is not on PATH.
func NodePath() (string, *output.ExitError) {
	p, err := exec.LookPath("node")
	if err != nil {
		return "", output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"Node.js is required to run 'checkout build'/'checkout dev' but was not found on PATH",
			"install Node.js >= 14.18.0 (https://nodejs.org) and ensure `node` is on your PATH")
	}
	return p, nil
}
