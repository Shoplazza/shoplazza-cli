package fnrun

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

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
			wantOutput: map[string]any{"a": float64(1)}},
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
			wantKind: KindFunctionError, wantOnline: "EngineOperationAbnormal with kind function_error (HTTP 200); the cart treats it as an empty output"},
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
		"wasm error: unreachable\n\t... maybe followed by omitted frames":    false,
	}
	for msg, want := range cases {
		if got := deepStackTrap(msg); got != want {
			t.Errorf("deepStackTrap(%q) = %v, want %v", msg, got, want)
		}
	}
	if ex := classify(errors.New(deep), "", ""); ex == nil || ex.Kind != KindStackOverflow {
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
