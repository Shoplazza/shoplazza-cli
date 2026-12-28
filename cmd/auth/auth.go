package auth

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	internalauth "github.com/Shoplazza/shoplazza-cli/v2/internal/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/interact"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"

	"github.com/spf13/cobra"
)

// NewCmdAuth creates the auth command group.
func NewCmdAuth(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Log in/out, view status and scopes, and switch store",
	}

	cmd.AddCommand(
		newCmdLogin(f),
		newCmdLogout(f),
		newCmdStatus(f),
		newCmdScopes(f),
		newCmdStore(f),
	)

	return cmd
}

func newCmdLogin(f *cmdutil.Factory) *cobra.Command {
	var (
		storeDomain     string
		scope           []string
		domain          []string
		uat             string
		timeoutSec      int
		pollIntervalSec int
		mergeScopes     bool
	)

	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in to your Shoplazza account",
		Long:  "Log in to your Shoplazza account via the browser OAuth flow; optionally select a store with --store-domain and request scopes with --scope or --domain.",
		Example: `  # Account-only login (no store, no scopes)
  shoplazza auth login

  # Log in and select a store, granting the scopes two domains need
  shoplazza auth login --store-domain my-store.myshoplazza.com --domain products,orders`,
		Args: cobra.NoArgs,
		// Interactive: waits on the browser OAuth callback.
		Annotations: map[string]string{cmdutil.AnnotationNotScannable: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Already-logged-in guard (human-only). A bare `auth login` while a
			// session exists is likely accidental, so confirm before re-running
			// OAuth. Flags that clearly intend a change (store / scope / domain /
			// merge / uat) skip the guard — that's a deliberate re-auth. Agents
			// (non-interactive) always proceed and never block.
			changeIntent := storeDomain != "" || len(domain) > 0 || len(scope) > 0 || mergeScopes ||
				firstNonEmpty(uat, os.Getenv("SHOPLAZZA_UAT")) != ""
			if cmdutil.Interactive(f) && !changeIntent {
				if st, sErr := internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient).CurrentStatus(); sErr == nil && st.LoggedIn {
					who := st.Account
					if who == "" {
						who = "your account"
					}
					title := "Already logged in as " + who
					if st.CurrentStore != "" {
						title += " (store " + st.CurrentStore + ")"
					}
					title += ". Re-authenticate?"
					ok, err := interact.Confirm(title)
					if err != nil {
						return err
					}
					if !ok {
						_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Keeping the current session.")
						return nil
					}
				}
			}

			if len(scope) > 0 {
				if err := internalauth.ValidateScopes(scope); err != nil {
					return output.ErrWithHint(
						output.ExitValidation, output.TypeValidation, err.Error(),
						"Run 'shoplazza auth scopes' to see all supported scopes")
				}
			}
			expandDomains := func(domains []string) ([]string, error) {
				scopes, err := internalauth.ExpandDomains(domains)
				if err != nil {
					return nil, output.ErrWithHint(
						output.ExitValidation, output.TypeValidation, err.Error(),
						"Pass a top-level CLI command name as --domain, e.g. products, orders, shop")
				}
				return scopes, nil
			}
			domainScopes, err := expandDomains(domain)
			if err != nil {
				return err
			}

			// Read once: effectiveUAT both skips the wizard and exempts a store login
			// from needing scopes.
			effectiveUAT := firstNonEmpty(uat, os.Getenv("SHOPLAZZA_UAT"))

			// Ask only for what the flags left unanswered, then re-expand.
			wizardRan := false
			fl := loginFlags{
				storeDomain: storeDomain,
				domain:      domain,
				scope:       scope,
				uat:         effectiveUAT,
				mergeScopes: mergeScopes,
			}
			if steps := stepsFor(fl); len(steps) > 0 && cmdutil.Interactive(f) {
				if fl, err = runLoginWizard(steps, fl); err != nil {
					return err
				}
				storeDomain, domain = fl.storeDomain, fl.domain
				if domainScopes, err = expandDomains(domain); err != nil {
					return err
				}
				wizardRan = true
			}

			// scope is OPTIONAL: pure-account login (no flags) is valid.
			effectiveScopes := internalauth.DedupePreserveOrder(append(append([]string{}, scope...), domainScopes...))

			// Authorization REPLACES the account's granted set server-side, and
			// SyncAfterLogin then trims every profile to it — so a narrow re-login
			// (e.g. just read_inventory) revokes unrelated scopes mid-task,
			// including other profiles'. --merge-scopes re-requests the union;
			// the default keeps the historical replace semantics untouched.
			requested := effectiveScopes
			keptFromGrant := 0
			wholeGrant := true
			if mergeScopes && len(effectiveScopes) > 0 {
				if acct := f.Config.Account(); acct != nil {
					var granted []string
					granted, wholeGrant = savedGrant(f, acct)
					effectiveScopes, keptFromGrant = unionWithGranted(effectiveScopes, granted)
				}
			}

			normalizedStore := ""
			if storeDomain != "" {
				normalizedStore = cmdutil.NormalizeStoreDomain(storeDomain)
				if normalizedStore == "" {
					return output.ErrValidation("--store-domain must not be empty")
				}
			}

			// Interactive store login requires scopes; the --uat / SHOPLAZZA_UAT path
			// is exempt (the store token inherits the UAT's account scopes).
			// Also covers the non-interactive path, where no form validator runs.
			if normalizedStore != "" && len(effectiveScopes) == 0 && effectiveUAT == "" {
				return output.ErrWithHint(
					output.ExitValidation, output.TypeValidation,
					"selecting a store with --store-domain requires at least one scope",
					"pass --scope or --domain, e.g. --domain products,orders. Run 'shoplazza auth scopes' to list scopes.")
			}

			manager := internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient)

			// After the wizard the summary is the card; otherwise it is unchanged.
			if wizardRan {
				interact.Summary(f.IOStreams.ErrOut, loginSummaryRows(normalizedStore, domain, scope)...)
			} else {
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "Summary:\n")
				if normalizedStore != "" {
					_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  Store:      %s\n", normalizedStore)
				} else {
					_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  Store:      (account only)\n")
				}
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  Scopes (%d): %s\n", len(effectiveScopes), strings.Join(effectiveScopes, ", "))
			}
			if keptFromGrant > 0 {
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  (--merge-scopes kept %d previously granted scope(s))\n", keptFromGrant)
			}
			if !wholeGrant {
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  warning: the scopes granted before are not fully on record; any scope not listed above will be lost\n")
			}
			_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "\n")

			result, err := manager.Login(
				context.Background(),
				normalizedStore,
				effectiveScopes,
				uat,
				time.Duration(timeoutSec)*time.Second,
				time.Duration(pollIntervalSec)*time.Second,
				func(authorizeURL string) {
					_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "Open this URL to authorize in your browser:\n\n  %s\n\n", authorizeURL)
					_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "Waiting for authorization...\n")
				},
			)
			if err != nil {
				return output.ErrWithHint(
					output.ExitAuth, output.TypeAuth,
					fmt.Sprintf("login failed: %s", err.Error()),
					"Run 'shoplazza auth login' to retry")
			}

			_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "\nOK: Login successful!\n")
			if result.StoreWarning != "" {
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  warning: %s\n", result.StoreWarning)
			}
			if result.Status.CurrentStore != "" {
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  Current store: %s\n", result.Status.CurrentStore)
			}
			if len(result.Status.GrantedScopes) > 0 {
				_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  Granted scopes: %s\n", strings.Join(result.Status.GrantedScopes, " "))
			}
			_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "  UAT: %s\n", result.UAT)

			// If the requested --store-domain failed live validation, don't create
			// or activate a profile for it (result.Status.CurrentStore is already "").
			storeArg := normalizedStore
			if result.StoreWarning != "" {
				storeArg = ""
			}
			// Only a store-token exchange reports the real grant, so validate
			// --scope only when one happened.
			if storeArg != "" {
				if err := cmdutil.ValidateScopeSubset(scope, result.Status.GrantedScopes); err != nil {
					return err
				}
			}
			// Default path passes the raw --scope flag exactly as before. Under
			// --merge-scopes the profile records the full effective set instead,
			// so a later lazy re-mint keeps the merged token's reach.
			syncScopes := scope
			if mergeScopes && len(effectiveScopes) > 0 {
				syncScopes = effectiveScopes
			}
			profileName, err := SyncAfterLogin(f, result, storeArg, syncScopes, f.IOStreams.ErrOut)
			if err != nil {
				return output.ErrInternal("failed to sync profile state: %v", err)
			}
			// A top-up without --store-domain is for the profile in use.
			if mergeScopes && normalizedStore == "" && result.Flow == "web" {
				if p, perr := cmdutil.ResolveProfile(f, cmd); perr == nil {
					if err := addProfileScopes(f, p.Name, requested); err != nil {
						return output.ErrInternal("failed to update profile scopes: %v", err)
					}
				}
			}
			// Persist the login-time exchange under the profile key so the new
			// profile lands ready ("valid"), instead of re-minting on first use.
			// Best-effort: a failed write self-heals via the Gate's lazy mint.
			if profileName != "" && result.StoreToken != nil {
				if perr := internalauth.PersistProfileToken(internalauth.AuthDir(f.ConfigPath), profileName, result.StoreToken); perr != nil {
					_, _ = fmt.Fprintf(f.IOStreams.ErrOut, "warning: store token not cached (will re-mint on next use): %v\n", perr)
				}
			}

			// Store warning is shown in the stderr summary only, not echoed in the JSON.
			return output.PrintBody(cmd.OutOrStdout(), map[string]any{
				"ok":     true,
				"action": "login",
				"flow":   result.Flow,
				"uat":    result.UAT,
				"status": result.Status,
			}, cmdutil.GetFormat(cmd), cmdutil.GetJQ(cmd))
		},
	}

	cmd.Flags().StringVarP(&storeDomain, "store-domain", "s", "", "Optional store hostname to select on login (e.g. my-store.myshoplazza.com). When set on an interactive login, also pass --scope or --domain. Distinct from --domain.")
	cmd.Flags().StringSliceVar(&scope, "scope", nil, "Requested OAuth scopes (space or comma separated). e.g. read_product,write_product")
	cmd.Flags().StringSliceVar(&domain, "domain", nil, domainFlagHelp())
	cmd.Flags().StringVar(&uat, "uat", "", "Log in non-interactively with an existing account UAT (skips the browser; obtain it from 'auth login' on another machine).")
	cmd.Flags().IntVar(&timeoutSec, "timeout", 300, "Web-flow polling timeout in seconds.")
	cmd.Flags().IntVar(&pollIntervalSec, "poll-interval", 2, "Web-flow poll interval in seconds.")
	cmd.Flags().BoolVar(&mergeScopes, "merge-scopes", false, "Also re-request every previously granted scope (authorization replaces the grant server-side, so a narrow re-login otherwise revokes scopes parallel tasks rely on).")
	return cmd
}

// firstNonEmpty returns the first non-empty string, or "".
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// savedGrant returns the account's granted scopes and whether they are all known.
// A login can leave them unrecorded; the store tokens minted since then list them.
func savedGrant(f *cmdutil.Factory, acct *core.AccountConfig) (granted []string, whole bool) {
	if len(acct.GrantedScopes) > 0 {
		return acct.GrantedScopes, true
	}
	for _, p := range f.Config.Profiles {
		meta, _ := internalauth.LoadProfileMeta(internalauth.AuthDir(f.ConfigPath), p.Name)
		granted = append(granted, meta.GrantedScopes...)
		if len(p.Scopes) == 0 && len(meta.GrantedScopes) > 0 { // an unlimited profile's token carries the whole grant
			whole = true
		}
	}
	return granted, whole
}

// unionWithGranted merges previously granted account scopes into a scope
// request, preserving the request's order first. Returns the merged set and
// how many scopes were carried over from the prior grant.
func unionWithGranted(requested, granted []string) ([]string, int) {
	merged := internalauth.DedupePreserveOrder(append(append([]string{}, requested...), granted...))
	return merged, len(merged) - len(internalauth.DedupePreserveOrder(requested))
}

// domainFlagHelp builds the --domain help text from the live scope map.
func domainFlagHelp() string {
	return "Requested CLI domains (top-level command names, comma-separated). " +
		"e.g. --domain products,orders. Each domain expands into the OAuth scopes " +
		"that module needs.\nAvailable: " +
		strings.Join(internalauth.TopLevelDomains(), ", ") + ", " + internalauth.DomainAll + "."
}

func newCmdLogout(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Log out and clear all profiles and stored credentials",
		// Mutates the local keychain.
		Annotations: map[string]string{cmdutil.AnnotationNotScannable: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			manager := internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient)

			// Only confirm when logging out actually clears something. If there's
			// no account session and no profiles, logout is a no-op — don't prompt
			// to confirm nothing (Logout/wipe below stay idempotent either way).
			st, sErr := manager.CurrentStatus()
			hasState := sErr != nil || st.LoggedIn || st.UATAvailable || len(f.Config.Profiles) > 0
			if hasState {
				// Human-only confirmation; agents/pipes/CI proceed unchanged.
				if err := cmdutil.ConfirmDestructive(f,
					"Log out? This clears all profiles and stored credentials on this machine."); err != nil {
					return err
				}
			}

			_, err := manager.Logout()
			if err != nil {
				return output.Errorf(output.ExitAPI, output.TypeAuth, "logout failed: %s", err.Error())
			}
			if err := wipeV2OnLogout(f); err != nil {
				return output.ErrInternal("failed to clear profile state: %v", err)
			}
			return output.PrintBody(cmd.OutOrStdout(), map[string]any{
				"ok":                 true,
				"action":             "logout",
				"already_logged_out": !hasState,
			}, cmdutil.GetFormat(cmd), cmdutil.GetJQ(cmd))
		},
	}
}

func newCmdStatus(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show current authentication status",
		Long:  "Show whether you are logged in, the active account and store, granted scopes, and every configured profile.",
		Example: `  # Show authentication status
  shoplazza auth status

  # Human-readable output
  shoplazza auth status --format pretty`,
		Annotations: map[string]string{cmdutil.AnnotationAuthFree: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			manager := internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient)
			status, err := manager.CurrentStatus()
			if err != nil {
				return output.Errorf(output.ExitInternal, output.TypeInternal, "failed to read auth state: %s", err.Error())
			}

			out := map[string]any{
				"logged_in":      status.LoggedIn,
				"account":        status.Account,
				"user_id":        status.UserID,
				"granted_scopes": status.GrantedScopes,
				"uat_available":  status.UATAvailable,
				"uat_expires_at": status.UATExpiresAt,
				"profiles":       internalauth.ProfileRows(f.Config, internalauth.AuthDir(f.ConfigPath)),
			}
			if len(status.Stores) > 0 {
				out["stores"] = status.Stores
			}

			return output.PrintBody(cmd.OutOrStdout(), out, cmdutil.GetFormat(cmd), cmdutil.GetJQ(cmd))
		},
	}
}

func newCmdScopes(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "scopes",
		Short: "Show supported scopes and the account-level scopes currently granted",
		RunE: func(cmd *cobra.Command, _ []string) error {
			manager := internalauth.NewManager(f.Config, f.ConfigPath, f.AuthClient)
			state, err := manager.LoadState()
			if err != nil {
				return output.Errorf(output.ExitInternal, output.TypeInternal, "failed to read auth state: %s", err.Error())
			}
			return output.PrintBody(cmd.OutOrStdout(), map[string]any{
				"current_store":    manager.Config.CurrentStoreDomain(),
				"granted_scopes":   state.GrantedScopes,
				"supported_scopes": internalauth.SupportedScopes(),
			}, cmdutil.GetFormat(cmd), cmdutil.GetJQ(cmd))
		},
	}
}
