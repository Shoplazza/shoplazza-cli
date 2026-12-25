package cmdutil

import (
	"context"
	"errors"
	"os"
	"strings"

	internalauth "github.com/Shoplazza/shoplazza-cli/v2/internal/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"

	"github.com/spf13/cobra"
)

// AnnotationAuthFree marks a cobra command that performs purely local work
// (no Shoplazza API calls); auth gates skip commands carrying this annotation.
const AnnotationAuthFree = "shoplazza.authfree"

// translateAuthErr maps an AccessTokenReadyForProfile failure to the right
// exit class: a non-2xx exchange response keeps its server message/status
// with a re-auth hint; anything else is a generic auth-class error.
func translateAuthErr(f *Factory, err error) error {
	hint := StoreTokenHint(f, "re-authenticate with the scopes this command needs, e.g. '"+
		LoginCommand(f, "--domain checkout")+"' for checkout extensions "+
		"(run 'shoplazza auth login --help' to list domains)")
	var httpErr *client.HTTPError
	if errors.As(err, &httpErr) {
		return output.ErrAPIAuthHint(httpErr.StatusCode, httpErr.Body, httpErr.RequestID, hint)
	}
	return output.ErrWithHint(
		output.ExitAuth, output.TypeAuth,
		"store access token unavailable: "+err.Error(),
		hint,
	)
}

// RequireAuth resolves the target profile (4-level: --profile, env, config,
// error) and injects its store base URL + bearer token onto f.Client. Returns
// a typed ExitError on any failure.
//
// SHOPLAZZA_ACCESS_TOKEN bypasses login/minting (CI / test injection), but a
// store target is still required: SHOPLAZZA_CLI_API_BASE_URL wins outright
// (even over a configured profile); otherwise the profile resolves the store
// domain. Neither available is a loud error, not a silent no-op.
//
// It also injects the cli-user-id header (audit attribution) when one is
// resolvable — see CliUserID.
func RequireAuth(ctx context.Context, f *Factory, cmd *cobra.Command) error {
	token, err := AccessTokenEnv()
	if err != nil {
		return err
	}
	if token != "" {
		// An injected token skips login state, so the audit id must be injected
		// too: a stale local login would attribute the call to the wrong user.
		if u := os.Getenv("SHOPLAZZA_CLI_API_BASE_URL"); u != "" {
			f.Client.SetBaseURL(u)
			f.Client.SetBearerToken(token)
			f.Client.SetCliUserID(CliUserIDEnv())
			return nil
		}
		p, err := ResolveProfile(f, cmd)
		if err != nil {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				"SHOPLAZZA_ACCESS_TOKEN is set but no store target is available",
				"set SHOPLAZZA_CLI_API_BASE_URL, or provide a profile (config.json / --profile / SHOPLAZZA_CLI_PROFILE)")
		}
		f.Client.SetBaseURL("https://" + p.StoreDomain)
		f.Client.SetBearerToken(token)
		f.Client.SetCliUserID(CliUserIDEnv())
		return nil
	}

	p, err := ResolveProfile(f, cmd)
	if err != nil {
		return err
	}
	mgr := internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient)
	tok, err := ProfileToken(ctx, f, mgr, *p)
	if err != nil {
		return translateAuthErr(f, err)
	}
	f.Client.SetBaseURL("https://" + p.StoreDomain)
	f.Client.SetBearerToken(tok)
	f.Client.SetCliUserID(cliUserIDFrom(mgr))
	return nil
}

// ProfileToken returns p's store token and records p as the profile in use.
func ProfileToken(ctx context.Context, f *Factory, mgr *internalauth.Manager, p core.ProfileConfig) (string, error) {
	f.ProfileInUse = p.Name
	return mgr.AccessTokenReadyForProfile(ctx, f.ConfigPath, p)
}

// LoginCommand returns the login that adds want (a --scope or --domain flag) to
// the grant and to the profile in use.
func LoginCommand(f *Factory, want string) string {
	login := "shoplazza auth login " + want + " --merge-scopes"
	// Name the profile when a plain login would add the scopes to another one.
	if p, err := ResolveProfile(f, nil); f.ProfileInUse != "" && (err != nil || p.Name != f.ProfileInUse) {
		login += " --profile " + f.ProfileInUse
	}
	return login
}

// StoreTokenHint is the hint for a store token that could not be obtained. A
// limited profile needs all of its own scopes granted, whatever the command.
func StoreTokenHint(f *Factory, unlimited string) string {
	if p := f.Config.FindProfile(f.ProfileInUse); p != nil && len(p.Scopes) > 0 {
		return "run '" + LoginCommand(f, "--scope "+strings.Join(p.Scopes, ",")) + "', then retry"
	}
	return unlimited
}

// EnvAccessToken injects a store access token in place of the saved login.
const EnvAccessToken = "SHOPLAZZA_ACCESS_TOKEN"

// AccessTokenEnv returns the injected token, "" when the variable is unset, and an error when it is set but blank.
func AccessTokenEnv() (string, error) {
	token, set := os.LookupEnv(EnvAccessToken)
	if set && strings.TrimSpace(token) == "" {
		return "", output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			EnvAccessToken+" is set but empty",
			"set it to a store access token, or unset it to use the login saved by 'shoplazza auth login'")
	}
	return token, nil
}

// EnvCliUserID overrides the cli-user-id header value.
const EnvCliUserID = "SHOPLAZZA_CLI_USER_ID"

// CliUserIDEnv returns the env override, or "" when unset.
func CliUserIDEnv() string { return strings.TrimSpace(os.Getenv(EnvCliUserID)) }

// cliUserIDFrom resolves the cli-user-id header value (audit attribution):
// the env override first, else the login user id captured at login time.
// Best-effort — an unresolvable id omits the header rather than failing the
// command, and no network call is made on this path.
func cliUserIDFrom(mgr *internalauth.Manager) string {
	if v := CliUserIDEnv(); v != "" {
		return v
	}
	state, err := mgr.LoadState()
	if err != nil {
		return ""
	}
	return state.UserID
}

// CliUserID resolves the header value for callers that build their own store
// client instead of going through the gate.
func CliUserID(f *Factory) string {
	return cliUserIDFrom(internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient))
}
