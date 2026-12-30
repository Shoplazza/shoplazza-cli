package jsbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// entryFile is a file of scripts/jsbuild; path is relative and slash-separated.
type entryFile struct {
	path string
	data []byte
}

// EnsureToolchain returns the directory to run the Node entries from. The npm
// package does not depend on the build tools (Vite and others): the first build
// copies the entries into the user cache dir and installs the locked tools next
// to them, where Node finds them before any other copy on the machine. A
// checkout that has the tools is used as it is.
func EnsureToolchain(ctx context.Context, pkgRoot string) (string, *output.ExitError) {
	src := filepath.Join(pkgRoot, "scripts", "jsbuild")
	for _, dir := range []string{src, pkgRoot} {
		if isDir(filepath.Join(dir, "node_modules", "vite")) {
			return src, nil
		}
	}

	files, err := entryFiles(src)
	if errors.Is(err, fs.ErrNotExist) {
		return "", output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"the build tools for checkout extensions are not part of this installation",
			"install the CLI from npm: npm install -g shoplazza-cli")
	}
	if err != nil {
		return "", output.ErrInternal("cannot read %s: %s", src, err.Error())
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", output.ErrInternal("cannot resolve the user cache dir: %s", err.Error())
	}
	sum := sha256.New()
	for _, f := range files {
		fmt.Fprintf(sum, "%s\x00%d\x00", f.path, len(f.data))
		sum.Write(f.data)
	}
	root := filepath.Join(cache, "shoplazza-cli", "jsbuild")
	dir := filepath.Join(root, fmt.Sprintf("%s-%s-%s", runtime.GOOS, runtime.GOARCH, hex.EncodeToString(sum.Sum(nil)[:6])))
	if !hasTools(dir) {
		if exitErr := installToolchain(ctx, files, root, dir); exitErr != nil {
			return "", exitErr
		}
	}
	return dir, nil
}

func entryFiles(src string) ([]entryFile, error) {
	var files []entryFile
	fsys := os.DirFS(src)
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "__tests__" {
				return fs.SkipDir
			}
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		files = append(files, entryFile{p, data})
		return err
	})
	return files, err
}

// installToolchain installs into a temp dir and renames it to dir, replacing a
// dir that has lost its tools.
func installToolchain(ctx context.Context, files []entryFile, root, dir string) *output.ExitError {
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
	for _, f := range files {
		to := filepath.Join(tmp, filepath.FromSlash(f.path))
		err := os.MkdirAll(filepath.Dir(to), 0o755)
		if err == nil {
			err = os.WriteFile(to, f.data, 0o644)
		}
		if err != nil {
			return output.ErrInternal("cannot write %s: %s", to, err.Error())
		}
	}

	fmt.Fprintln(os.Stderr, "Installing the build tools for checkout extensions (once, then reused) ...")
	cmd := exec.CommandContext(ctx, npmPath, "ci", "--no-dry-run", "--ignore-scripts", "--include=optional", "--no-audit", "--no-fund")
	cmd.Dir = tmp
	cmd.Stdout = os.Stderr // keep stdout clean for the build's JSON protocol
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if err == nil && !hasTools(tmp) {
		err = errors.New("npm reported success but did not install them")
	}
	if err != nil {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("installing the build tools failed: %s", err.Error()),
			"check the network and the npm registry in use (npm config get registry), then retry")
	}
	if !hasTools(dir) {
		_ = os.RemoveAll(dir)
	}
	if err := os.Rename(tmp, dir); err != nil && !hasTools(dir) { // a parallel build may have finished first
		return output.ErrInternal("cannot move the build tools to %s: %s", dir, err.Error())
	}
	return nil
}

func hasTools(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "node_modules", "vite", "package.json"))
	return err == nil
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
