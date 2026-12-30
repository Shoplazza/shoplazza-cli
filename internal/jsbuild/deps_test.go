package jsbuild

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/testenv"
)

// fakeNpm puts a stub `npm` on PATH that records its args and cwd to logPath,
// then runs extra commands (e.g. "exit 1"). On Windows the stub must be a
// `npm.cmd` so exec.LookPath resolves it (via PATHEXT) instead of the runner's
// real npm.
func fakeNpm(t *testing.T, logPath, extra string) {
	t.Helper()
	bin := t.TempDir()
	name, script := "npm", "#!/bin/sh\necho \"$@\" > "+logPath+"\npwd >> "+logPath+"\n"+extra+"\n"
	if runtime.GOOS == "windows" {
		name = "npm.cmd"
		script = "@echo off\r\necho %* > \"" + logPath + "\"\r\ncd >> \"" + logPath + "\"\r\n" + extra + "\r\n"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

// newProject creates a dir with a package.json, mimicking a scaffolded app root.
func newProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"name":"p"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestEnsureProjectDeps_InstallsWhenNodeModulesMissing(t *testing.T) {
	root := newProject(t)
	log := filepath.Join(t.TempDir(), "npm.log")
	fakeNpm(t, log, "")

	if exitErr := EnsureProjectDeps(context.Background(), root); exitErr != nil {
		t.Fatalf("unexpected error: %v", exitErr)
	}
	rec, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("npm was not invoked: %v", err)
	}
	got := string(rec)
	if !strings.Contains(got, "install") {
		t.Errorf("npm args %q should contain 'install'", got)
	}
	if resolved, _ := filepath.EvalSymlinks(root); !strings.Contains(got, resolved) && !strings.Contains(got, root) {
		t.Errorf("npm should run in project root %q, got %q", root, got)
	}
}

func TestEnsureProjectDeps_SkipsWhenNodeModulesPresent(t *testing.T) {
	root := newProject(t)
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "npm.log")
	fakeNpm(t, log, "")

	if exitErr := EnsureProjectDeps(context.Background(), root); exitErr != nil {
		t.Fatalf("unexpected error: %v", exitErr)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("npm must not run when node_modules already exists")
	}
}

func TestEnsureProjectDeps_SkipsWhenAncestorHasNodeModules(t *testing.T) {
	// Module resolution walks upward, so an ancestor node_modules already
	// satisfies imports — no install needed (e.g. cwd is extensions/<id>).
	parent := t.TempDir()
	if err := os.Mkdir(filepath.Join(parent, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent, "extensions", "demo")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "package.json"), []byte(`{"name":"demo"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "npm.log")
	fakeNpm(t, log, "")

	if exitErr := EnsureProjectDeps(context.Background(), child); exitErr != nil {
		t.Fatalf("unexpected error: %v", exitErr)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("npm must not run when an ancestor dir has node_modules")
	}
}

func TestEnsureProjectDeps_SkipsWhenNoPackageJSON(t *testing.T) {
	root := t.TempDir() // no package.json
	log := filepath.Join(t.TempDir(), "npm.log")
	fakeNpm(t, log, "")

	if exitErr := EnsureProjectDeps(context.Background(), root); exitErr != nil {
		t.Fatalf("unexpected error: %v", exitErr)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("npm must not run without a package.json")
	}
}

func TestEnsureProjectDeps_SkipsWhenNpmNotOnPath(t *testing.T) {
	root := newProject(t)
	t.Setenv("PATH", t.TempDir()) // empty dir: no npm

	// Missing npm is not fatal here: the build proceeds and, on failure, the
	// unresolved-import validation hint guides the user.
	if exitErr := EnsureProjectDeps(context.Background(), root); exitErr != nil {
		t.Fatalf("missing npm must be a silent skip, got %v", exitErr)
	}
}

func TestEnsureProjectDeps_InstallFailure_IsValidationWithHint(t *testing.T) {
	root := newProject(t)
	log := filepath.Join(t.TempDir(), "npm.log")
	fakeNpm(t, log, "exit 1")

	exitErr := EnsureProjectDeps(context.Background(), root)
	if exitErr == nil {
		t.Fatal("expected an ExitError when npm install fails")
	}
	if exitErr.Code != output.ExitValidation || exitErr.Detail.Type != output.TypeValidation {
		t.Errorf("got code=%d type=%q, want validation", exitErr.Code, exitErr.Detail.Type)
	}
	if !strings.Contains(exitErr.Detail.Hint, "npm install") {
		t.Errorf("hint %q should point at running npm install manually", exitErr.Detail.Hint)
	}
}

// newToolchainPkg creates a package root holding scripts/jsbuild, and
// points the user cache dir at a temp dir.
func newToolchainPkg(t *testing.T, lock string) string {
	t.Helper()
	testenv.IsolateConfigDir(t)
	t.Setenv("XDG_CACHE_HOME", "")
	root := t.TempDir()
	dir := filepath.Join(root, "scripts", "jsbuild")
	if err := os.MkdirAll(filepath.Join(dir, "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"package.json": `{"name":"t"}`, "package-lock.json": lock, "dev/index.js": "entry"} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const (
	mkViteUnix    = "/bin/mkdir -p node_modules/vite && echo {} > node_modules/vite/package.json"
	mkViteWindows = "mkdir node_modules\\vite && echo {} > node_modules\\vite\\package.json"
)

func mkVite() string {
	if runtime.GOOS == "windows" {
		return mkViteWindows
	}
	return mkViteUnix
}

func TestEnsureToolchain_InstallsOncePerVersion(t *testing.T) {
	root := newToolchainPkg(t, "lock-1")
	src := filepath.Join(root, "scripts", "jsbuild")
	log := filepath.Join(t.TempDir(), "npm.log")
	fakeNpm(t, log, mkVite())

	first, exitErr := EnsureToolchain(context.Background(), root)
	if exitErr != nil {
		t.Fatalf("unexpected error: %v", exitErr)
	}
	rec, _ := os.ReadFile(log)
	if !strings.Contains(string(rec), "ci") || !strings.Contains(string(rec), "--ignore-scripts") ||
		!strings.Contains(string(rec), "--no-dry-run") {
		t.Errorf("npm args %q should be a locked install without scripts that is no dry run", rec)
	}
	if !isDir(filepath.Join(first, "node_modules", "vite")) {
		t.Errorf("%s should hold the installed tools", first)
	}
	if got, _ := os.ReadFile(DevEntryPath(first)); string(got) != "entry" {
		t.Errorf("the entries should be next to the tools, got %q", got)
	}

	_ = os.Remove(log)
	if again, exitErr := EnsureToolchain(context.Background(), root); exitErr != nil || again != first {
		t.Fatalf("second call: %q err %v, want %q", again, exitErr, first)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("npm must not run again for the same files")
	}

	if err := os.Remove(filepath.Join(first, "node_modules", "vite", "package.json")); err != nil {
		t.Fatal(err)
	}
	if again, exitErr := EnsureToolchain(context.Background(), root); exitErr != nil || again != first || !hasTools(first) {
		t.Fatalf("damaged tools: got %q err %v, want them installed again in %q", again, exitErr, first)
	}

	for _, name := range []string{"package-lock.json", "dev/index.js"} {
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(name)), []byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
		next, exitErr := EnsureToolchain(context.Background(), root)
		if exitErr != nil || next == first {
			t.Errorf("a changed %s must install into another directory, got %q err %v", name, next, exitErr)
		}
		first = next
	}
}

func TestEnsureToolchain_UsesToolsInTheCheckout(t *testing.T) {
	for _, dir := range []string{"scripts/jsbuild/node_modules/vite", "node_modules/vite"} {
		root := newToolchainPkg(t, "lock")
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(t.TempDir(), "npm.log")
		fakeNpm(t, log, "")
		got, exitErr := EnsureToolchain(context.Background(), root)
		if want := filepath.Join(root, "scripts", "jsbuild"); exitErr != nil || got != want {
			t.Fatalf("%s: got %q err %v, want %q", dir, got, exitErr, want)
		}
		if _, err := os.Stat(log); !os.IsNotExist(err) {
			t.Errorf("%s: npm must not run when the tools are already there", dir)
		}
	}
}

func TestEnsureToolchain_Failures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
		hint  string
	}{
		{"install fails", func(t *testing.T, _ string) { fakeNpm(t, filepath.Join(t.TempDir(), "l"), "exit 1") }, "registry"},
		{"npm installs nothing", func(t *testing.T, _ string) { fakeNpm(t, filepath.Join(t.TempDir(), "l"), "") }, "registry"},
		{"npm missing", func(t *testing.T, _ string) { t.Setenv("PATH", t.TempDir()) }, "Node.js"},
		{"no manifest", func(t *testing.T, root string) {
			fakeNpm(t, filepath.Join(t.TempDir(), "l"), "")
			_ = os.RemoveAll(filepath.Join(root, "scripts"))
		}, "npm install -g shoplazza-cli"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := newToolchainPkg(t, "lock")
			tc.setup(t, root)
			_, exitErr := EnsureToolchain(context.Background(), root)
			if exitErr == nil || exitErr.Code != output.ExitValidation {
				t.Fatalf("got %v, want a validation error", exitErr)
			}
			if !strings.Contains(exitErr.Detail.Hint, tc.hint) {
				t.Errorf("hint %q should mention %q", exitErr.Detail.Hint, tc.hint)
			}
			cache, _ := os.UserCacheDir()
			left, _ := filepath.Glob(filepath.Join(cache, "shoplazza-cli", "jsbuild", "*"))
			if len(left) != 0 {
				t.Errorf("a failed install must leave nothing behind, found %v", left)
			}
		})
	}
}
