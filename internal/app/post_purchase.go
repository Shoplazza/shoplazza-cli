package app

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// A checkout_post_purchase extension (Shopify's type name) is one checkout
// extension with two entries: src/index.js renders the post-purchase page, and
// src/should-redirect.js runs on the server after payment at the ShouldRedirect
// point to decide whether to show it. Both are built and uploaded; the
// extension carries the page bundle as resource_url and the server bundle
// alongside it.
const (
	TypePostPurchase = "checkout_post_purchase"
	// postPurchaseTemplate is the checkout page template the extension hangs on.
	postPurchaseTemplate = "post_purchase"
	// RoleShouldRedirect marks the copy of a checkout_post_purchase extension
	// built for its server entry; the extension itself has no role.
	RoleShouldRedirect = "should-redirect"

	shouldRedirectSuffix      = "-should-redirect" // server bundle name: <dir>-should-redirect
	shouldRedirectEntry       = "src/should-redirect.js"
	pageEntry                 = "src/index.js"
	shouldRedirectServerPoint = "Checkout::PostPurchase::ShouldRedirect"
	extensionTypePage         = "page"
	// serverResourceField carries the server bundle URL in the upsert body;
	// the point it runs at goes in extends_fields as serverPoint.
	serverResourceField = "server_resource_url"
)

// isCheckoutType reports whether t builds and upserts as a checkout extension.
func isCheckoutType(t string) bool {
	return t == "checkout" || t == TypePostPurchase
}

// redirectExportPattern matches an exported shouldRedirect function or binding.
var redirectExportPattern = regexp.MustCompile(
	`export\s+(?:async\s+)?function\s*\*?\s*shouldRedirect\b|export\s+(?:const|let|var)\s+shouldRedirect\b|export\s*\{[^}]*\bshouldRedirect\b[^}]*\}`)

// validatePostPurchase checks what the platform cannot recover from at deploy
// time: one checkout_post_purchase extension per app, and both entries present
// with shouldRedirect exported.
func validatePostPurchase(root string, locals []LocalExt) *output.ExitError {
	var dirs []string
	for _, l := range locals {
		if l.Type == TypePostPurchase {
			dirs = append(dirs, l.Dir)
		}
	}
	if len(dirs) > 1 {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"an app can have only one checkout_post_purchase extension: extensions/"+strings.Join(dirs, ", extensions/"),
			"keep one checkout_post_purchase directory and remove the others")
	}
	if len(dirs) == 0 {
		return nil
	}
	// The server entry builds into dist/<dir>-should-redirect.*; a directory of
	// that name would build into the same files and overwrite it.
	for _, l := range locals {
		if l.Dir == dirs[0]+shouldRedirectSuffix {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				"extensions/"+l.Dir+" has the name the server entry of extensions/"+dirs[0]+" builds into",
				"rename extensions/"+l.Dir)
		}
	}
	for _, entry := range []string{pageEntry, shouldRedirectEntry} {
		rel := filepath.ToSlash(filepath.Join(project.ExtensionsDir, dirs[0], entry))
		src, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return output.ErrValidation("checkout_post_purchase extension is missing its entry %s", rel)
			}
			return output.ErrInternal("read %s: %v", rel, err)
		}
		if entry == shouldRedirectEntry && !redirectExportPattern.Match(src) {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				rel+" does not export shouldRedirect",
				"export the function the platform calls after payment: export async function shouldRedirect({ order, changeset }) { ... }")
		}
	}
	return nil
}

// shouldRedirectBuild is the copy of a checkout_post_purchase extension that
// builds its server entry.
func shouldRedirectBuild(l LocalExt) LocalExt {
	l.Role = RoleShouldRedirect
	return l
}

// buildTarget returns the entry (relative to the extension directory) and the
// artifact name for a checkout build. Empty values keep the defaults
// (src/index.js, named after the directory).
func buildTarget(l LocalExt) (entry, name string) {
	if l.Role == RoleShouldRedirect {
		return shouldRedirectEntry, l.Dir + shouldRedirectSuffix
	}
	return "", ""
}

// postPurchaseConfig builds the extends_fields of a checkout_post_purchase
// extension: extension.json plus the page template, the page type and the
// point its server entry runs at.
func postPurchaseConfig(projectRoot, dir string) (map[string]any, *output.ExitError) {
	file, ex := loadCheckoutExtJSON(projectRoot, dir)
	if ex != nil {
		return nil, ex
	}
	cfg := make(map[string]any, len(file)+3)
	maps.Copy(cfg, file)
	cfg["templateName"] = postPurchaseTemplate
	cfg["extensionType"] = extensionTypePage
	cfg["serverPoint"] = shouldRedirectServerPoint
	return cfg, nil
}

// postPurchaseUpsertErr adds a hint when the store rejects a checkout or
// checkout_post_purchase extension.
func postPurchaseUpsertErr(l LocalExt, ex *output.ExitError) *output.ExitError {
	if !isCheckoutType(l.Type) || ex == nil || ex.Detail == nil {
		return ex
	}
	text := ex.Detail.Code + " " + ex.Detail.Message
	if strings.Contains(text, "EXTENSION_NOT_OWNED") {
		ex.Detail.Hint = "this extension was created on another development store and is not yet bound to this app: " +
			"run app deploy once on the store it was created on, then deploy from this store again"
		return ex
	}
	if l.Type != TypePostPurchase {
		return ex
	}
	if strings.Contains(text, "INVALID_SERVER_POINT") {
		ex.Detail.Hint = "this store's checkout does not support post-purchase extensions yet; try another development store or contact Shoplazza support"
	}
	if strings.Contains(text, "INVALID_SERVER_RESOURCE_URL") {
		ex.Detail.Hint = "the platform did not accept the uploaded should-redirect bundle; update the CLI and deploy again, or contact Shoplazza support"
	}
	if strings.Contains(text, "EXTENSION_BOUND_TO_OTHER_APP") {
		ex.Detail.Hint = "this extension id belongs to another app: clear id in shoplazza.extension.toml to create a new one"
	}
	return ex
}
