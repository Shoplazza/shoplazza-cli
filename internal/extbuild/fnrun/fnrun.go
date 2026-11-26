// Package fnrun runs a compiled function extension (WASI wasm) locally under
// the limits the online function engine applies, and classifies the outcome
// the way the engine does. It only maps "wasm + input → result"; no cobra.
//
// The engine here is wazero. Linear memory is enforced exactly; the native
// stack is not (wazero cannot cap it), and fuel does not exist, so a wall-clock
// timeout stands in for it. Fidelity reports this with every result.
package fnrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// Online engine limits (its configuration defaults, which production runs
// with unchanged). Change them here when production changes.
const (
	StackKB       = 512        // WASM_STACK_MEMORY; not enforceable on wazero, reported only
	MemoryKB      = 10240      // WASM_LINEAR_MEMORY
	Fuel          = 11_000_000 // WASM_INSTRUCTION_CODE_LENGTH (1100) x 10000; wazero has no fuel
	RunTimeoutMS  = 300        // WASM_RUN_TIMEOUT
	InputLimitKB  = 10240      // WASM_INPUT_LENGTH
	OutputLimitKB = 20480      // WASM_OUTPUT_LENGTH
	BinaryLimitKB = 2048       // WASM_BINARY_LENGTH, checked on upload

	// stderrLimitKB caps the stderr kept from one run; the rest is dropped
	// and the truncation noted. stdout keeps up to the output limit.
	stderrLimitKB = 1024

	wasmPageKB = 64
	memoryPage = MemoryKB / wasmPageKB // 160 pages

	// DefaultTimeout approximates the fuel budget with wall-clock time.
	DefaultTimeout = RunTimeoutMS * time.Millisecond

	wasiModule = "wasi_snapshot_preview1"
	startFunc  = "_start"
)

// Failure kinds. The validation ones mean the run never started.
const (
	KindInvalidArgument   = "invalid_argument"
	KindInputTooLarge     = "input_too_large"
	KindWasmTooLarge      = "wasm_too_large"
	KindUnsupportedImport = "unsupported_import"

	// Failures the online engine reports as EngineOperationAbnormal. The online
	// response does not carry these names yet; they classify the local run.
	KindStackOverflow   = "stack_overflow"
	KindLinearMemoryOOM = "linear_memory_oom"
	KindFuelExhausted   = "fuel_exhausted" // locally: the timeout standing in for fuel
	KindFunctionError   = "function_error" // the function's own failure: non-zero exit, other traps

	// Outcomes the online engine reports outside EngineOperationAbnormal.
	KindInvalidJSON    = "invalid_json"     // InvalidJsonOutput
	KindOutputTooLarge = "output_too_large" // HTTP 422
)

// Online outcomes, as the engine's run API reports them.
const (
	onlineAbnormal    = "EngineOperationAbnormal (HTTP 200; local kind: %s); the cart treats it as an empty output"
	onlineInvalidJSON = "InvalidJsonOutput (HTTP 200); the cart treats it as an empty output"
	onlineInputLimit  = "HTTP 400: input_json exceeds the input length limit"
	onlineOutputLimit = "HTTP 422: the output exceeds the output length limit"
	onlineBinaryLimit = "rejected on upload: the wasm exceeds the binary size limit"
)

// Error is a failed run. Validation errors happened before the function ran.
type Error struct {
	Kind       string
	Message    string
	Hint       string
	Online     string // what the online engine returns in this case
	Stdout     string
	Stderr     string
	Validation bool
}

func (e *Error) Error() string { return e.Message }

// Limits are the online limits, echoed with every result.
type Limits struct {
	StackKB       int   `json:"stack_kb"`
	MemoryKB      int   `json:"memory_kb"`
	Fuel          int64 `json:"fuel"`
	TimeoutMS     int64 `json:"timeout_ms"`
	InputLimitKB  int   `json:"input_limit_kb"`
	OutputLimitKB int   `json:"output_limit_kb"`
}

// Fidelity states which limits this run reproduces exactly and which only
// approximately, so a local pass is not read as an online guarantee.
type Fidelity struct {
	Memory string `json:"memory"` // exact
	Stack  string `json:"stack"`  // approx: no native stack cap; deep recursion fails when the module's own stack runs out
	Fuel   string `json:"fuel"`   // timeout_approx: wall-clock timeout instead of fuel
	Clock  string `json:"clock"`  // fixed: clocks never advance, as online
}

// Result is a successful run.
type Result struct {
	Output     any      `json:"output"`
	Stderr     string   `json:"stderr"`
	MemoryKB   uint32   `json:"memory_kb"`
	DurationMS int64    `json:"duration_ms"`
	Limits     Limits   `json:"limits"`
	Fidelity   Fidelity `json:"fidelity"`
}

// Run executes wasm's _start with input on stdin, the way the online engine
// does: stdout must hold the JSON output (a JSON string is decoded once more),
// proc_exit(0) is success. timeout <= 0 uses DefaultTimeout.
func Run(ctx context.Context, wasm, input []byte, timeout time.Duration) (*Result, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if ex := checkSizes(wasm, input); ex != nil {
		return nil, ex
	}
	cfg := wazero.NewRuntimeConfig().WithMemoryLimitPages(memoryPage).WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer rt.Close(ctx)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return nil, fmt.Errorf("instantiate WASI: %w", err)
	}
	compiled, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		return nil, validation(KindInvalidArgument, "not a valid wasm module: "+err.Error(), "")
	}
	if ex := checkImports(compiled); ex != nil {
		return nil, ex
	}
	if _, ok := compiled.ExportedFunctions()[startFunc]; !ok {
		return nil, validation(KindInvalidArgument, "the wasm module does not export _start",
			"the online engine only calls _start; compile with 'shoplazza app function compile'")
	}
	stdout := &cappedBuffer{max: OutputLimitKB * 1024}
	stderr := &cappedBuffer{max: stderrLimitKB * 1024}
	modCfg := wazero.NewModuleConfig().
		WithStdin(bytes.NewReader(input)).WithStdout(stdout).WithStderr(stderr).
		WithStartFunctions(). // call _start ourselves, after instantiation, to keep the memory
		WithWalltime(fixedWalltime, sys.ClockResolution(1)).
		WithNanotime(fixedNanotime, sys.ClockResolution(1))
	mod, err := rt.InstantiateModule(ctx, compiled, modCfg)
	if err != nil {
		return nil, fmt.Errorf("instantiate module: %w", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	began := time.Now()
	_, callErr := mod.ExportedFunction(startFunc).Call(runCtx)
	elapsed := time.Since(began)

	if ctx.Err() != nil {
		return nil, ctx.Err() // the caller gave up (Ctrl-C); not a function failure
	}
	if ex := classify(callErr, stdout.String(), stderr.String(), timeout); ex != nil {
		return nil, ex
	}
	if stdout.total > stdout.max {
		return nil, &Error{Kind: KindOutputTooLarge, Online: onlineOutputLimit, Stderr: stderr.String(),
			Message: fmt.Sprintf("output is %d KB; the limit is %d KB", stdout.total/1024, OutputLimitKB)}
	}
	output, ex := parseOutput(stdout.buf.Bytes(), stderr.String())
	if ex != nil {
		return nil, ex
	}
	return &Result{
		Output:     output,
		Stderr:     stderr.String(),
		MemoryKB:   memoryKB(mod.Memory()),
		DurationMS: elapsed.Milliseconds(),
		Limits:     onlineLimits(timeout),
		Fidelity:   Fidelity{Memory: "exact", Stack: "approx", Fuel: "timeout_approx", Clock: "fixed"},
	}, nil
}

// cappedBuffer keeps the first max bytes written to it and counts the rest,
// so a runaway function cannot exhaust memory through stdout or stderr.
// Writes never fail: the function sees its output accepted, as online.
type cappedBuffer struct {
	buf   bytes.Buffer
	max   int
	total int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.total += len(p)
	if room := c.max - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

// String is the kept bytes, with a note when some were dropped.
func (c *cappedBuffer) String() string {
	if c.total <= c.max {
		return c.buf.String()
	}
	return c.buf.String() + fmt.Sprintf("\n[truncated: %d more bytes]", c.total-c.buf.Len())
}

// The online WASI context has fixed clocks: time never advances.
func fixedWalltime() (int64, int32) { return 0, 0 }
func fixedNanotime() int64          { return 0 }

func checkSizes(wasm, input []byte) *Error {
	if len(input) > InputLimitKB*1024 {
		return &Error{Kind: KindInputTooLarge, Validation: true, Online: onlineInputLimit,
			Message: fmt.Sprintf("input is %d KB; the limit is %d KB", len(input)/1024, InputLimitKB)}
	}
	if len(wasm) > BinaryLimitKB*1024 {
		return &Error{Kind: KindWasmTooLarge, Validation: true, Online: onlineBinaryLimit,
			Message: fmt.Sprintf("wasm is %d KB; the upload limit is %d KB", len(wasm)/1024, BinaryLimitKB)}
	}
	return nil
}

// checkImports rejects modules that need more than WASI, e.g. a javy build
// with dynamic linking (imports the javy_quickjs_provider module).
func checkImports(m wazero.CompiledModule) *Error {
	for _, fn := range m.ImportedFunctions() {
		mod, name, _ := fn.Import()
		if mod != wasiModule {
			return validation(KindUnsupportedImport,
				fmt.Sprintf("the wasm imports %s.%s; only %s is available", mod, name, wasiModule),
				"recompile it with 'shoplazza app function compile' (a static javy module)")
		}
	}
	for _, mem := range m.ImportedMemories() {
		mod, name, _ := mem.Import()
		return validation(KindUnsupportedImport,
			fmt.Sprintf("the wasm imports memory %s.%s; only %s is available", mod, name, wasiModule),
			"recompile it with 'shoplazza app function compile' (a static javy module)")
	}
	return nil
}

func validation(kind, msg, hint string) *Error {
	return &Error{Kind: kind, Message: msg, Hint: hint, Validation: true}
}

const (
	hintEmptyOutput   = "online this run counts as an empty function output: the cart continues at original prices without an error"
	hintStackOverflow = "reduce recursion depth. " + hintEmptyOutput
)

// Keywords the online engine looks for in stderr when there is no trap, in
// priority order: QuickJS's stack overflow, and the out-of-memory line.
const (
	stderrStackOverflow = "stack overflow"
	stderrOutOfMemory   = "InternalError:out of memory;"
)

// abnormal builds a failure the online engine reports as EngineOperationAbnormal.
func abnormal(kind, msg, hint, stdout, stderr string) *Error {
	return &Error{Kind: kind, Message: msg, Hint: hint, Online: fmt.Sprintf(onlineAbnormal, kind), Stdout: stdout, Stderr: stderr}
}

// stderrFailure reads a stack or memory failure the function reported on
// stderr, as the online engine does without a trap; nil when there is none.
func stderrFailure(stdout, stderr string) *Error {
	switch {
	case strings.Contains(stderr, stderrStackOverflow):
		return abnormal(KindStackOverflow, "stack overflow", hintStackOverflow, stdout, stderr)
	case strings.Contains(stderr, stderrOutOfMemory):
		return abnormal(KindLinearMemoryOOM, "out of memory",
			fmt.Sprintf("linear memory is capped at %d KB. %s", MemoryKB, hintEmptyOutput), stdout, stderr)
	}
	return nil
}

// deepStackTrap reports a wazero trap that comes from running out of stack
// although wazero has no native stack cap: deep recursion exhausts the
// module's own C stack in linear memory first (out of bounds memory access),
// and wazero truncates the long call trace. The online engine, with a 512 KB
// native stack, traps earlier with "call stack exhausted" for the same code.
func deepStackTrap(msg string) bool {
	return strings.Contains(msg, "out of bounds memory access") && strings.Contains(msg, "omitted frames")
}

// classify maps the _start outcome, in this order: success, timeout, stack
// overflow, out of memory, non-zero exit, any other trap. nil = it returned
// (or exited 0); the output is checked next.
func classify(callErr error, stdout, stderr string, timeout time.Duration) *Error {
	if callErr == nil {
		return nil
	}
	var exit *sys.ExitError
	isExit := errors.As(callErr, &exit)
	if isExit && exit.ExitCode() == 0 {
		return nil
	}
	fail := func(kind, msg, hint string) *Error { return abnormal(kind, msg, hint, stdout, stderr) }
	switch {
	case isExit && (exit.ExitCode() == sys.ExitCodeDeadlineExceeded || exit.ExitCode() == sys.ExitCodeContextCanceled):
		// wazero has no fuel, so a wall-clock timeout cannot be told apart
		// from fuel exhaustion here; it is reported under the online kind.
		return fail(KindFuelExhausted,
			fmt.Sprintf("the function did not finish within the local %d ms wall-clock limit; "+
				"fuel cannot be measured locally, so this stands in for running out of fuel online", timeout.Milliseconds()),
			"look for unbounded loops (Date.now() never advances online); if the function is only slow on this machine, "+
				"retry with a larger --timeout. "+hintEmptyOutput)
	case strings.Contains(callErr.Error(), "stack overflow"):
		return fail(KindStackOverflow, "stack overflow: "+firstLine(callErr.Error()), hintStackOverflow)
	case deepStackTrap(callErr.Error()):
		return fail(KindStackOverflow, "stack overflow: the stack ran out ("+firstLine(callErr.Error())+")", hintStackOverflow)
	case stderrFailure(stdout, stderr) != nil:
		return stderrFailure(stdout, stderr)
	case isExit:
		return fail(KindFunctionError, fmt.Sprintf("module exited with code: %d", exit.ExitCode()), hintEmptyOutput)
	default:
		return fail(KindFunctionError, "wasm trap: "+firstLine(callErr.Error()), hintEmptyOutput)
	}
}

// parseOutput reads stdout as JSON; a JSON string is decoded once more. When
// it is not JSON, a stderr pointing at a stack or memory failure wins, as
// online (the error text lands in stderr).
func parseOutput(stdout []byte, stderr string) (any, *Error) {
	v, err := decodeJSON(stdout)
	if s, ok := v.(string); err == nil && ok {
		v, err = decodeJSON([]byte(s))
	}
	if err != nil {
		if ex := stderrFailure(string(stdout), stderr); ex != nil {
			return nil, ex
		}
		msg := "stdout is not JSON: " + err.Error()
		hint := "console.log writes to stdout and corrupts the output; use console.error for logs. " + hintEmptyOutput
		if stderr != "" { // online: stderr set → EngineOperationAbnormal
			return nil, abnormal(KindFunctionError, msg, hint, string(stdout), stderr)
		}
		return nil, &Error{Kind: KindInvalidJSON, Message: msg, Hint: hint,
			Online: onlineInvalidJSON, Stdout: string(stdout), Stderr: stderr}
	}
	return v, nil
}

// decodeJSON decodes exactly one JSON value, keeping numbers as json.Number
// so large integers (ids, cents) are not rounded through float64.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid character after top-level value")
	}
	return v, nil
}

func memoryKB(m api.Memory) uint32 {
	if m == nil {
		return 0
	}
	return m.Size() / 1024
}

func onlineLimits(timeout time.Duration) Limits {
	return Limits{StackKB: StackKB, MemoryKB: MemoryKB, Fuel: Fuel, TimeoutMS: timeout.Milliseconds(),
		InputLimitKB: InputLimitKB, OutputLimitKB: OutputLimitKB}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
