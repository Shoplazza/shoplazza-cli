package jsbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

const lockFile = "package-lock.json"

// EnsureToolchain returns the environment in which the Node entries find their
// build tools (Vite and others). The npm package does not depend on the tools:
// the first build installs the locked versions into the user cache dir. Tools
// already under pkgRoot, as in a checkout, are used as they are.
func EnsureToolchain(ctx context.Context, pkgRoot string) ([]string, *output.ExitError) {
	src := filepath.Join(pkgRoot, "scripts", "jsbuild")
	for _, dir := range []string{src, pkgRoot} {
		if isDir(filepath.Join(dir, "node_modules", "vite")) {
			return os.Environ(), nil
		}
	}

	lock, err := os.ReadFile(filepath.Join(src, lockFile))
	if err != nil {
		return nil, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"the build tools for checkout extensions are not part of this installation",
			"install the CLI from npm: npm install -g shoplazza-cli")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, output.ErrInternal("cannot resolve the user cache dir: %s", err.Error())
	}
	sum := sha256.Sum256(lock)
	root := filepath.Join(cache, "shoplazza-cli", "jsbuild")
	dir := filepath.Join(root, fmt.Sprintf("%s-%s-%s", runtime.GOOS, runtime.GOARCH, hex.EncodeToString(sum[:6])))
	if !isDir(dir) {
		if exitErr := installToolchain(ctx, src, root, dir); exitErr != nil {
			return nil, exitErr
		}
	}
	nodePath := filepath.Join(dir, "node_modules")
	if v := os.Getenv("NODE_PATH"); v != "" {
		nodePath += string(os.PathListSeparator) + v
	}
	return append(os.Environ(), "NODE_PATH="+nodePath), nil
}

// installToolchain installs into a temp dir and renames it to dir, so dir only
// ever exists complete.
func installToolchain(ctx context.Context, src, root, dir string) *output.ExitError {
	npmPath, err := exec.LookPath("npm")
	if err != nil {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"npm is required to install the build tools but was not found on PATH",
			"install Node.js (https://nodejs.org), which includes npm")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return output.ErrInternal("cannot create %s: %s", root, err.Error())
	}
	tmp, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return output.ErrInternal("cannot create a temp dir in %s: %s", root, err.Error())
	}
	defer os.RemoveAll(tmp)
	for _, name := range []string{"package.json", lockFile} {
		data, err := os.ReadFile(filepath.Join(src, name))
		if err == nil {
			err = os.WriteFile(filepath.Join(tmp, name), data, 0o644)
		}
		if err != nil {
			return output.ErrInternal("cannot copy %s: %s", name, err.Error())
		}
	}

	fmt.Fprintln(os.Stderr, "Installing the build tools for checkout extensions (first build only) ...")
	cmd := exec.CommandContext(ctx, npmPath, "ci", "--ignore-scripts", "--include=optional", "--no-audit", "--no-fund")
	cmd.Dir = tmp
	cmd.Stdout = os.Stderr // keep stdout clean for the build's JSON protocol
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("installing the build tools failed: %s", err.Error()),
			"check the network and the npm registry in use (npm config get registry), then retry")
	}
	if err := os.Rename(tmp, dir); err != nil && !isDir(dir) { // a parallel build may have finished first
		return output.ErrInternal("cannot move the build tools to %s: %s", dir, err.Error())
	}
	return nil
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
