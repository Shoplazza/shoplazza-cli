package appcmd

import (
	"fmt"
	"io"

	"github.com/charmbracelet/huh"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/interact"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// --type values. The flag is kebab-case; the API value is app.AppType*.
const (
	typeFlagStandard      = "standard"
	typeFlagExtensionOnly = "extension-only"
)

// Labels of the type picker and the summary card.
const (
	labelStandard      = "App with a server"
	labelExtensionOnly = "Extension-only app (no server)"
)

// serverOnlyDashboardKeys are the [dashboard] keys only an app with a server
// uses; an extension-only app has nothing to point them at.
var serverOnlyDashboardKeys = []string{"app_url", "redirect_url", "embed"}

// parseAppType maps a --type value to its API value; "" means not given.
func parseAppType(s string) (string, error) {
	switch s {
	case "":
		return "", nil
	case typeFlagStandard:
		return app.AppTypeStandard, nil
	case typeFlagExtensionOnly:
		return app.AppTypeExtensionOnly, nil
	}
	return "", output.ErrWithHint(output.ExitValidation, output.TypeValidation,
		fmt.Sprintf("invalid --type %q", s),
		fmt.Sprintf("use --type %s or --type %s", typeFlagStandard, typeFlagExtensionOnly))
}

// appTypeOrStandard reports an app type, treating "" (an older server, or no
// type asked for) as a standard app.
func appTypeOrStandard(appType string) string {
	if app.IsExtensionOnly(appType) {
		return app.AppTypeExtensionOnly
	}
	return app.AppTypeStandard
}

// appTypeLabel names an app type for humans.
func appTypeLabel(appType string) string {
	if app.IsExtensionOnly(appType) {
		return labelExtensionOnly
	}
	return labelStandard
}

// askTypeIfUnset asks for the app type when the wizard settled on creating an
// app and --type was not given; it returns the type and a summary-card row, or
// the given type and no row when nothing was asked. Linking asks nothing: the
// app already has a type. wizardAsked reports whether the wizard asked anything:
// when the flags answered every question the type is not asked either, and an
// unset type stays "" (a standard app), as off a terminal.
func askTypeIfUnset(fl initFlags, appType string, typeGiven, wizardAsked bool, ask func() (string, error)) (string, string, error) {
	if fl.name == "" || typeGiven || !wizardAsked {
		return appType, "", nil
	}
	got, err := ask()
	if err != nil {
		return "", "", err
	}
	return got, interact.Field("Type", appTypeLabel(got)), nil
}

// promptAppType is the type picker of `app init`.
func promptAppType() (string, error) {
	v := app.AppTypeStandard
	err := interact.Run(func() *huh.Form {
		return interact.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title("What kind of app?").
				Description("An extension-only app needs no server, app URL or redirect URL.").
				Options(
					huh.NewOption(labelStandard, app.AppTypeStandard),
					huh.NewOption(labelExtensionOnly, app.AppTypeExtensionOnly),
				).
				Value(&v),
		))
	})
	return v, err
}

// warnServerOnlyDashboard tells the developer that an extension-only app does
// not use the [dashboard] URL keys present in its config; they are ignored.
func warnServerOnlyDashboard(errW io.Writer, configName string, dash project.Dashboard) {
	var keys []string
	if dash.AppURL != "" {
		keys = append(keys, "app_url")
	}
	if dash.RedirectURL != "" {
		keys = append(keys, "redirect_url")
	}
	for _, k := range keys {
		fmt.Fprintf(errW, "warning: %s sets [dashboard] %s, which an extension-only app does not need; it is ignored\n", configName, k)
	}
}
