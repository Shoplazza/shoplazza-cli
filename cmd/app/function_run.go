package appcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/fnrun"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// functionRunInput is what `app function run` executes.
type functionRunInput struct {
	Wasm    []byte
	Input   []byte
	Timeout time.Duration
}

func newCmdFunctionRun(f *cmdutil.Factory) *cobra.Command {
	var name, wasmPath, inputPath, path string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run a function extension locally under the online limits",
		Long: `Run a function extension's WASM locally with an input JSON, the way the online
function engine runs it: the input goes to stdin, only _start is called, and
stdout must hold the JSON output.

Linear memory (10240 KB) is enforced exactly. The online native stack
(512 KB) and instruction budget (11,000,000 fuel) cannot be reproduced here:
deep recursion fails only once the module's own stack runs out, and --timeout
stands in for the fuel budget. Clocks never advance, as online. The result's
"fidelity" field says so; a local pass is not a guarantee online.

A failed run exits 1 with error type "function"; its subtype is the online
engine's kind (stack_overflow, linear_memory_oom, fuel_exhausted,
function_error) or invalid_json / output_too_large, and "online" says what the
engine returns for it.

--name compiles extensions/<name> first (like 'app function compile');
--wasm runs an existing file. No login or network is needed beyond the first
javy download.`,
		Example: `  # Compile and run a function extension
  shoplazza app function run --name my-function --input cart.json

  # Run a compiled wasm, input from stdin
  shoplazza app function run --wasm app-deploy/my-function.wasm --input - < cart.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name != "" && wasmPath != "" {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"--name and --wasm are mutually exclusive", "pass one of them").WithSubtype(fnrun.KindInvalidArgument)
			}
			if inputPath == "" {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"--input is required", "pass a JSON file, or - to read stdin").WithParam("input").WithSubtype(fnrun.KindInvalidArgument)
			}
			if wasmPath == "" {
				if err := cmdutil.ResolveFlags(cmd, f,
					cmdutil.PromptField{Flag: "name", Title: "Function extension (directory under extensions/)", Picker: localFunctionOptions},
				); err != nil {
					return err
				}
				if err := requireExtensionName(name); err != nil {
					return err
				}
			}
			in, err := readRunInput(cmd.InOrStdin(), inputPath)
			if err != nil {
				return err
			}
			if wasmPath == "" {
				if wasmPath, err = compileFunction(cmd.Context(), path, name, cmd.ErrOrStderr()); err != nil {
					return err
				}
			}
			wasm, rErr := os.ReadFile(wasmPath)
			if rErr != nil {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"cannot read --wasm: "+rErr.Error(), "check the path, or pass --name to compile").WithParam("wasm").WithSubtype(fnrun.KindInvalidArgument)
			}
			return runFunction(cmd.Context(), functionRunInput{Wasm: wasm, Input: in, Timeout: timeout},
				cmd.OutOrStdout(), cmdutil.GetFormat(cmd))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Function extension directory under extensions/ (compiled first); or use --wasm")
	cmd.Flags().StringVar(&wasmPath, "wasm", "", "Compiled function wasm to run; or use --name")
	cmd.Flags().StringVar(&inputPath, "input", "", "Input JSON file (the online input_json), or - for stdin (required)")
	cmd.Flags().DurationVar(&timeout, "timeout", fnrun.DefaultTimeout, "Wall-clock limit standing in for the online fuel budget")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	return cmd
}

// readRunInput reads --input (a file, or - for stdin) and checks it is JSON.
func readRunInput(stdin io.Reader, path string) ([]byte, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(stdin)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"cannot read --input: "+err.Error(), "pass a JSON file, or - to read stdin").WithParam("input").WithSubtype(fnrun.KindInvalidArgument)
	}
	if !json.Valid(b) {
		return nil, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"--input is not valid JSON", "pass the cart input JSON the function receives online").WithParam("input").WithSubtype(fnrun.KindInvalidArgument)
	}
	return b, nil
}

// runFunction runs the wasm and prints the result; a failed run becomes a
// validation error (it never started) or a function error carrying the
// function's stdout, stderr and the online outcome.
func runFunction(ctx context.Context, in functionRunInput, w io.Writer, format string) error {
	res, err := fnrun.Run(ctx, in.Wasm, in.Input, in.Timeout)
	if err == nil {
		return output.PrintAPISuccess(w, res, format, "")
	}
	var fe *fnrun.Error
	if !errors.As(err, &fe) {
		if errors.Is(err, context.Canceled) {
			return output.ErrCanceled()
		}
		return output.ErrInternal("run function: %v", err)
	}
	if fe.Validation {
		ex := output.ErrWithHint(output.ExitValidation, output.TypeValidation, fe.Message, fe.Hint).WithSubtype(fe.Kind)
		if fe.Online != "" {
			ex = ex.WithField("online", fe.Online)
		}
		return ex
	}
	return output.ErrWithHint(output.ExitAPI, output.TypeFunction, fe.Message, fe.Hint).
		WithSubtype(fe.Kind).
		WithField("online", fe.Online).
		WithField("stdout", fe.Stdout).
		WithField("stderr", fe.Stderr)
}
