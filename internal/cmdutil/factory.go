package cmdutil

import (
	"fmt"
	"io"
	"os"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/build"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/migrate"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// IOStreams groups command IO handles.
type IOStreams struct {
	In     io.Reader
	Out    io.Writer
	ErrOut io.Writer
}

// Factory bundles common dependencies for commands.
type Factory struct {
	IOStreams  IOStreams
	ConfigPath string
	Config     core.CliConfig
	Client     *client.Client
	AuthClient *client.Client
	// ProfileInUse names the profile whose store token this command uses; empty
	// when no profile is involved.
	ProfileInUse string
}

// NewDefaultFactory creates a minimal default command factory.
//
// Two-phase wiring: the store Client starts with an empty base URL and no
// token — RequireAuth (the auth gate) resolves the target profile and
// injects both once a command that needs them actually runs. Auth-free
// commands never touch either.
func NewDefaultFactory() *Factory {
	configPath, pathErr := core.DefaultConfigPath()
	// One-time v1->v2 migration. Errors surface as a stderr warning rather
	// than blocking: auth-free commands must keep working even on a broken
	// migration, and login-requiring commands will fail loudly at the gate.
	// No config dir (e.g. a bad SHOPLAZZA_CLI_CONFIG_DIR on --help): nothing to migrate.
	if pathErr != nil {
		fmt.Fprintf(os.Stderr, "warning: cannot locate config dir: %v\n", pathErr)
	} else if err := migrate.Run(configPath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: config migration failed: %v\n", err)
	}
	cfg, _ := core.LoadConfig(configPath)

	authBaseURL := os.Getenv("SHOPLAZZA_CLI_AUTH_BASE_URL")
	if authBaseURL == "" {
		authBaseURL = build.DefaultAuthBaseURL
	}

	return &Factory{
		IOStreams: IOStreams{
			In:     os.Stdin,
			Out:    os.Stdout,
			ErrOut: os.Stderr,
		},
		ConfigPath: configPath,
		Config:     cfg,
		Client:     client.New(""),
		AuthClient: client.New(authBaseURL),
	}
}

// Interactive reports whether f may draw prompts: its stdin and stderr must
// both be real terminals with no escape hatch set. A stream that is not an
// *os.File carries no TTY, so the gate closes.
func Interactive(f *Factory) bool {
	in, inOK := f.IOStreams.In.(*os.File)
	errOut, errOK := f.IOStreams.ErrOut.(*os.File)
	return inOK && errOK && output.Interactive(in, errOut, os.LookupEnv)
}
