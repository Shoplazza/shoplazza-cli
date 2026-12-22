package fnrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/sys"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/fnrun/fnruntest"
)

func TestRun(t *testing.T) {
	cases := []struct {
		name       string
		wasm       []byte
		input      string
		timeout    time.Duration
		wantOutput any
		wantKind   string
		wantValid  bool // a validation error (the function never ran)
		wantOnline string
		wantMemKB  uint32
	}{
		{name: "echo", wasm: fnruntest.Echo(), input: `{"cart":{"line_items":[]}}`,
			wantOutput: map[string]any{"cart": map[string]any{"line_items": []any{}}}},
		{name: "JSON string output is decoded once more", wasm: fnruntest.Stdout(`"{\"a\":1}"`),
			wantOutput: map[string]any{"a": json.Number("1")}},
		{name: "large integers keep their precision", wasm: fnruntest.Stdout(`{"id":12345678901234567890}`),
			wantOutput: map[string]any{"id": json.Number("12345678901234567890")}},
		{name: "trailing data after the JSON is invalid", wasm: fnruntest.Stdout(`{} {}`),
			wantKind: KindInvalidJSON, wantOnline: onlineInvalidJSON},
		{name: "stderr does not fail valid output", wasm: fnruntest.StdoutStderr(`{}`, "debug"),
			wantOutput: map[string]any{}},
		{name: "proc_exit(0) is success", wasm: fnruntest.Exit(`{"ok":true}`, 0),
			wantOutput: map[string]any{"ok": true}},
		{name: "proc_exit(1)", wasm: fnruntest.Exit(`{}`, 1), wantKind: KindFunctionError},
		{name: "infinite recursion", wasm: fnruntest.Recurse(), timeout: 10 * time.Second, wantKind: KindStackOverflow},
		{name: "memory grows to 160 pages only", wasm: fnruntest.GrowAll(),
			wantOutput: map[string]any{}, wantMemKB: MemoryKB},
		{name: "infinite loop times out", wasm: fnruntest.Spin(), timeout: 100 * time.Millisecond, wantKind: KindFuelExhausted},
		{name: "non-JSON output, empty stderr", wasm: fnruntest.Stdout("trigger test..."),
			wantKind: KindInvalidJSON, wantOnline: onlineInvalidJSON},
		{name: "non-JSON output, stderr set", wasm: fnruntest.StdoutStderr("log{}", "oops"),
			wantKind: KindFunctionError, wantOnline: "EngineOperationAbnormal (HTTP 200; local kind: function_error); the cart treats it as an empty output"},
		{name: "QuickJS out of memory on stderr", wasm: fnruntest.StdoutStderr("x", "InternalError:out of memory;"),
			wantKind: KindLinearMemoryOOM},
		{name: "QuickJS stack overflow on stderr", wasm: fnruntest.StdoutStderr("x", "InternalError: stack overflow"),
			wantKind: KindStackOverflow},
		{name: "dynamic import", wasm: fnruntest.EnvImport(), wantKind: KindUnsupportedImport, wantValid: true},
		{name: "not wasm", wasm: []byte("nope"), wantKind: KindInvalidArgument, wantValid: true},
		{name: "input too large", wasm: fnruntest.Echo(), input: strings.Repeat("x", InputLimitKB*1024+1),
			wantKind: KindInputTooLarge, wantValid: true},
		{name: "output too large", wasm: fnruntest.BigArray(21), timeout: 10 * time.Second, wantKind: KindOutputTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			timeout := tc.timeout
			if timeout == 0 {
				timeout = 5 * time.Second // generous under -race; limits are tested above
			}
			res, err := Run(context.Background(), tc.wasm, []byte(tc.input), timeout)
			if tc.wantKind != "" {
				var fe *Error
				if !errors.As(err, &fe) {
					t.Fatalf("want *Error %s, got %v (res %+v)", tc.wantKind, err, res)
				}
				if fe.Kind != tc.wantKind || fe.Validation != tc.wantValid {
					t.Fatalf("kind = %s validation=%v, want %s validation=%v (%s)", fe.Kind, fe.Validation, tc.wantKind, tc.wantValid, fe.Message)
				}
				if tc.wantOnline != "" && fe.Online != tc.wantOnline {
					t.Errorf("online = %q, want %q", fe.Online, tc.wantOnline)
				}
				if !fe.Validation && fe.Online == "" {
					t.Errorf("a run failure must say what happens online")
				}
				return
			}
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !reflect.DeepEqual(res.Output, tc.wantOutput) {
				t.Errorf("output = %#v, want %#v", res.Output, tc.wantOutput)
			}
			if tc.wantMemKB != 0 && res.MemoryKB != tc.wantMemKB {
				t.Errorf("memory_kb = %d, want %d", res.MemoryKB, tc.wantMemKB)
			}
			if res.Fidelity.Memory != "exact" || res.Fidelity.Fuel != "timeout_approx" || res.Limits.MemoryKB != MemoryKB {
				t.Errorf("fidelity/limits = %+v / %+v", res.Fidelity, res.Limits)
			}
		})
	}
}

func TestDeepStackTrap(t *testing.T) {
	deep := "wasm error: out of bounds memory access\nwasm stack trace:\n\t.$9()\n\t... maybe followed by omitted frames"
	cases := map[string]bool{
		deep: true,
		"wasm error: out of bounds memory access\nwasm stack trace:\n\t.$9()": false, // shallow: a real bad access
		"wasm error: unreachable\n\t... maybe followed by omitted frames":     false,
	}
	for msg, want := range cases {
		if got := deepStackTrap(msg); got != want {
			t.Errorf("deepStackTrap(%q) = %v, want %v", msg, got, want)
		}
	}
	if ex := classify(errors.New(deep), "", "", DefaultTimeout); ex == nil || ex.Kind != KindStackOverflow {
		t.Fatalf("deep out-of-bounds trap should classify as stack_overflow, got %+v", ex)
	}
}

func TestRun_DefaultTimeoutIsOnlineValue(t *testing.T) {
	res, err := Run(context.Background(), fnruntest.Stdout("{}"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Limits.TimeoutMS != RunTimeoutMS {
		t.Fatalf("timeout_ms = %d, want %d", res.Limits.TimeoutMS, RunTimeoutMS)
	}
}

// TestRun_OnlineTestLimitWasm runs the online engine's own limit-test module
// when FNRUN_TEST_LIMIT_WASM points at it (manual, not in CI).
func TestRun_OnlineTestLimitWasm(t *testing.T) {
	path := os.Getenv("FNRUN_TEST_LIMIT_WASM")
	if path == "" {
		t.Skip("set FNRUN_TEST_LIMIT_WASM to js_test_limit.wasm to run")
	}
	wasm, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{`{}`, `{"test":{"stackMemoryOom":true}}`, `{"test":{"linearMemoryOom":true}}`,
		`{"test":{"fuelConsumeExceedLimit":true}}`, `{"test":{"timeout":true}}`} {
		res, err := Run(context.Background(), wasm, []byte(in), 0)
		var fe *Error
		if errors.As(err, &fe) {
			t.Logf("%s → %s: %s | stderr=%q", in, fe.Kind, fe.Message, fe.Stderr)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		t.Logf("%s → ok %v (%d ms, %d KB)", in, res.Output, res.DurationMS, res.MemoryKB)
	}
}

func TestCappedBuffer(t *testing.T) {
	cases := []struct {
		name       string
		writes     []string
		max        int
		wantKept   string
		wantTotal  int
		wantString string
	}{
		{name: "under the cap", writes: []string{"ab", "c"}, max: 4, wantKept: "abc", wantTotal: 3, wantString: "abc"},
		{name: "exactly the cap", writes: []string{"abcd"}, max: 4, wantKept: "abcd", wantTotal: 4, wantString: "abcd"},
		{name: "over the cap in one write", writes: []string{"abcdef"}, max: 4, wantKept: "abcd", wantTotal: 6,
			wantString: "abcd\n[truncated: 2 more bytes]"},
		{name: "over the cap across writes", writes: []string{"abc", "def", "g"}, max: 4, wantKept: "abcd", wantTotal: 7,
			wantString: "abcd\n[truncated: 3 more bytes]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &cappedBuffer{max: tc.max}
			for _, w := range tc.writes {
				if n, err := c.Write([]byte(w)); n != len(w) || err != nil {
					t.Fatalf("Write(%q) = %d, %v; want the whole write accepted", w, n, err)
				}
			}
			if c.buf.String() != tc.wantKept || c.total != tc.wantTotal || c.String() != tc.wantString {
				t.Fatalf("kept %q total %d string %q; want %q %d %q", c.buf.String(), c.total, c.String(), tc.wantKept, tc.wantTotal, tc.wantString)
			}
		})
	}
}

// A timeout names the local limit and says it stands in for fuel.
func TestClassify_TimeoutMessage(t *testing.T) {
	ex := classify(sys.NewExitError(sys.ExitCodeDeadlineExceeded), "", "", 250*time.Millisecond)
	if ex == nil || ex.Kind != KindFuelExhausted {
		t.Fatalf("classify = %v, want %s", ex, KindFuelExhausted)
	}
	for _, want := range []string{"250 ms wall-clock limit", "fuel cannot be measured locally"} {
		if !strings.Contains(ex.Message, want) {
			t.Errorf("message %q lacks %q", ex.Message, want)
		}
	}
	if !strings.Contains(ex.Hint, "--timeout") {
		t.Errorf("hint %q should mention --timeout", ex.Hint)
	}
}

// wasmHeader is an empty module: valid, but it exports nothing.
var wasmHeader = []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}

// memoryImport is a module importing env.memory (min 1 page) and nothing else.
func memoryImport() []byte {
	payload := []byte{0x01, 0x03, 'e', 'n', 'v', 0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00, 0x01}
	return append(append(append([]byte{}, wasmHeader...), 0x02, byte(len(payload))), payload...)
}

func TestRun_Rejections(t *testing.T) {
	cases := []struct {
		name     string
		wasm     []byte
		wantKind string
		wantMsg  string
	}{
		{"no _start export", wasmHeader, KindInvalidArgument, "does not export _start"},
		{"imported memory", memoryImport(), KindUnsupportedImport, "imports memory env.memory"},
		{"wasm over the upload limit", make([]byte, BinaryLimitKB*1024+1), KindWasmTooLarge, "upload limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Run(context.Background(), tc.wasm, []byte(`{}`), 0)
			var fe *Error
			if !errors.As(err, &fe) {
				t.Fatalf("Run error = %v, want *Error", err)
			}
			if fe.Kind != tc.wantKind || !fe.Validation || !strings.Contains(fe.Error(), tc.wantMsg) {
				t.Fatalf("got kind %q validation %v msg %q; want %q containing %q", fe.Kind, fe.Validation, fe.Error(), tc.wantKind, tc.wantMsg)
			}
		})
	}
}

// A caller that gives up (Ctrl-C) gets its context error, not a function failure.
func TestRun_CallerContextDone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Run(ctx, fnruntest.Spin(), []byte(`{}`), 10*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run error = %v, want the caller's context error", err)
	}
	var fe *Error
	if errors.As(err, &fe) {
		t.Fatalf("a caller cancel must not be classified as %s", fe.Kind)
	}
}

func TestClassify_TrapsAndExits(t *testing.T) {
	cases := []struct {
		name     string
		callErr  error
		stderr   string
		wantKind string
		wantMsg  string
	}{
		{"trap with an OOM line on stderr", errors.New("wasm error: unreachable"), "InternalError:out of memory;", KindLinearMemoryOOM, "out of memory"},
		{"non-zero exit", sys.NewExitError(2), "", KindFunctionError, "module exited with code: 2"},
		{"other trap keeps the first line", errors.New("wasm error: unreachable\nwasm stack trace:\n\tf()"), "", KindFunctionError, "wasm trap: wasm error: unreachable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ex := classify(tc.callErr, "", tc.stderr, time.Second)
			if ex == nil || ex.Kind != tc.wantKind || ex.Message != tc.wantMsg && !strings.Contains(ex.Message, tc.wantMsg) {
				t.Fatalf("classify = %+v, want kind %q msg %q", ex, tc.wantKind, tc.wantMsg)
			}
			if strings.Contains(ex.Message, "\n") {
				t.Fatalf("message must be one line: %q", ex.Message)
			}
		})
	}
}

func TestFixedClocksAndHelpers(t *testing.T) {
	if sec, nsec := fixedWalltime(); sec != 0 || nsec != 0 {
		t.Fatalf("walltime = %d.%d, want 0", sec, nsec)
	}
	if fixedNanotime() != 0 {
		t.Fatal("nanotime must not advance")
	}
	if memoryKB(nil) != 0 {
		t.Fatal("memoryKB(nil) must be 0")
	}
	if got := firstLine("one"); got != "one" {
		t.Fatalf("firstLine = %q", got)
	}
}
