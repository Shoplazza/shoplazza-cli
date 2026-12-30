package jsbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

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
	if !complete(dir) {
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

// installToolchain installs into a temp dir and moves it to dir.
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
	if err == nil && !isDir(filepath.Join(tmp, "node_modules", "vite")) {
		err = errors.New("npm reported success but did not install them")
	}
	if err != nil {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("installing the build tools failed: %s", err.Error()),
			"check the network and the npm registry in use (npm config get registry), then retry")
	}
	if err := recordFiles(tmp); err != nil {
		return output.ErrInternal("cannot list the build tools in %s: %s", tmp, err.Error())
	}
	if err := moveTools(tmp, dir); err != nil {
		return output.ErrInternal("cannot move the build tools to %s: %s", dir, err.Error())
	}
	return nil
}

// moveTools renames from to to, replacing incomplete tools there. It retries for
// two seconds: on Windows a virus scan of the new files blocks the rename.
func moveTools(from, to string) error {
	for i := 0; ; i++ {
		err := os.Rename(from, to)
		if err == nil || complete(to) { // a parallel build may have finished first
			return nil
		}
		if i == 20 {
			return err
		}
		_ = os.RemoveAll(to)
		time.Sleep(100 * time.Millisecond)
	}
}

// sizesFile maps each file of the installed tools to its size.
const sizesFile = ".sizes.json"

func recordFiles(dir string) error {
	sizes := map[string]int64{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		sizes[rel] = info.Size()
		return err
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(sizes)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, sizesFile), data, 0o644)
}

// complete reports whether every recorded file is still in dir at its full size.
func complete(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, sizesFile))
	if err != nil {
		return false
	}
	var sizes map[string]int64
	if json.Unmarshal(data, &sizes) != nil || len(sizes) == 0 {
		return false
	}
	for rel, size := range sizes {
		info, err := os.Lstat(filepath.Join(dir, rel))
		if err != nil || info.Size() != size {
			return false
		}
	}
	return true
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
