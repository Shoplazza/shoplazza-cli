package app

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/fsx"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// A checkout_post_purchase extension directory deploys as two checkout extensions: the
// should-redirect extension decides after payment whether to show the page, and
// the page extension renders it. Role (also the toml table holding each id)
// tells them apart. The toml type follows Shopify's checkout_post_purchase; the
// app server and checkout keep their own names, mapped here.
const (
	TypePostPurchase = "checkout_post_purchase"
	// postPurchaseTemplate is the checkout page template both halves hang on.
	postPurchaseTemplate = "post_purchase"
	// The app server stores the page half as TypePostPurchase and the
	// should-redirect half as this type; `app dev`/`deploy` match local halves
	// to remote ones by them.
	TypeCheckoutPostPurchaseShouldRedirect = "checkout_post_purchase_should_redirect"
	RoleShouldRedirect                     = "should-redirect"
	RolePage                               = "page"

	ShouldRedirectSuffix      = "-should-redirect"
	shouldRedirectEntry       = "src/should-redirect.js"
	pageEntry                 = "src/index.js"
	shouldRedirectServerPoint = "Checkout::PostPurchase::ShouldRedirect"
	extensionTypeServer       = "server"
	extensionTypePage         = "page"
)

// isCheckoutType reports whether t builds and upserts as a checkout extension.
func isCheckoutType(t string) bool {
	switch t {
	case "checkout", TypeCheckoutPostPurchaseShouldRedirect, TypePostPurchase:
		return true
	}
	return false
}

// redirectExportPattern matches an exported shouldRedirect function or binding.
var redirectExportPattern = regexp.MustCompile(
	`export\s+(?:async\s+)?function\s*\*?\s*shouldRedirect\b|export\s+(?:const|let|var)\s+shouldRedirect\b|export\s*\{[^}]*\bshouldRedirect\b[^}]*\}`)

// expandPostPurchase turns one checkout_post_purchase directory into its two checkout
// extensions, should-redirect first: the page names it as its source.
func expandPostPurchase(dir string, et scanExtToml) []LocalExt {
	return []LocalExt{
		{Dir: dir, Name: et.Name + ShouldRedirectSuffix, Type: TypeCheckoutPostPurchaseShouldRedirect, Version: et.Version,
			ExtensionID: et.ShouldRedirect.ID, Role: RoleShouldRedirect},
		{Dir: dir, Name: et.Name, Type: TypePostPurchase, Version: et.Version,
			ExtensionID: et.Page.ID, Role: RolePage},
	}
}

// validatePostPurchase checks what the platform cannot recover from at deploy
// time: one checkout_post_purchase directory per app, no clash with the derived names,
// and both entries present with shouldRedirect exported.
func validatePostPurchase(root string, locals []LocalExt) *output.ExitError {
	var dirs []string
	namesByDir := map[string][]string{}
	for _, l := range locals {
		namesByDir[l.Name] = append(namesByDir[l.Name], l.Dir)
		if l.Role == RoleShouldRedirect {
			dirs = append(dirs, "extensions/"+l.Dir)
		}
	}
	if len(dirs) > 1 {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"an app can have only one checkout_post_purchase extension: "+strings.Join(dirs, ", "),
			"keep one checkout_post_purchase directory and remove the others")
	}
	for _, l := range locals {
		if l.Role == "" && l.Type == "checkout" && strings.HasSuffix(l.Name, ShouldRedirectSuffix) {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				fmt.Sprintf("extensions/%s: checkout extension name %q ends with %q, which is reserved for checkout_post_purchase extensions", l.Dir, l.Name, ShouldRedirectSuffix),
				"rename the extension in its shoplazza.extension.toml")
		}
		if l.Role != "" && len(namesByDir[l.Name]) > 1 {
			dup := slicesUnique(namesByDir[l.Name])
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				fmt.Sprintf("extension name %q is used more than once (extensions/%s)", l.Name, strings.Join(dup, ", extensions/")),
				fmt.Sprintf("a checkout_post_purchase extension named <name> also takes <name>%s: rename one of them", ShouldRedirectSuffix))
		}
	}
	for _, l := range locals {
		if l.Role == "" {
			continue
		}
		entry, _ := buildTarget(l)
		rel := filepath.ToSlash(filepath.Join(project.ExtensionsDir, l.Dir, entry))
		src, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return output.ErrValidation("checkout_post_purchase extension is missing its entry %s", rel)
			}
			return output.ErrInternal("read %s: %v", rel, err)
		}
		if l.Role == RoleShouldRedirect && !redirectExportPattern.Match(src) {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				rel+" does not export shouldRedirect",
				"export the function the platform calls after payment: export async function shouldRedirect({ order, changeset }) { ... }")
		}
	}
	return nil
}

func slicesUnique(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// buildTarget returns the entry (relative to the extension directory) and the
// artifact name for a checkout build. Empty values keep the defaults
// (src/index.js, named after the directory).
func buildTarget(l LocalExt) (entry, name string) {
	switch l.Role {
	case RoleShouldRedirect:
		return shouldRedirectEntry, l.Dir + ShouldRedirectSuffix
	case RolePage:
		return pageEntry, ""
	default:
		return "", ""
	}
}

// postPurchaseConfig builds the extends_fields for one half of a checkout_post_purchase
// extension. Both halves use the post_purchase checkout template; extensionType tells
// them apart (server runs after payment, page renders). The page carries
// extension.json plus its should-redirect extension's id as source.
func postPurchaseConfig(projectRoot string, l LocalExt, shouldRedirectID string) (map[string]any, *output.ExitError) {
	if l.Role == RoleShouldRedirect {
		return map[string]any{
			"templateName":  postPurchaseTemplate,
			"extensionType": extensionTypeServer,
			"serverPoint":   shouldRedirectServerPoint,
		}, nil
	}
	if shouldRedirectID == "" {
		return nil, output.ErrInternal("checkout_post_purchase page %q has no should-redirect extension id", l.Name)
	}
	file, ex := loadCheckoutExtJSON(projectRoot, l.Dir)
	if ex != nil {
		return nil, ex
	}
	cfg := make(map[string]any, len(file)+3)
	maps.Copy(cfg, file)
	cfg["templateName"] = postPurchaseTemplate
	cfg["extensionType"] = extensionTypePage
	cfg["source"] = shouldRedirectID
	return cfg, nil
}

// postPurchaseUpsertErr adds a hint when the store rejects the checkout_post_purchase
// fields, which means its checkout does not support post-purchase pages yet.
func postPurchaseUpsertErr(l LocalExt, ex *output.ExitError) *output.ExitError {
	if l.Role == "" || ex == nil || ex.Detail == nil {
		return ex
	}
	text := ex.Detail.Code + " " + ex.Detail.Message
	if strings.Contains(text, "InvalidServerPoint") || strings.Contains(text, "InvalidTemplateName") {
		ex.Detail.Hint = "this store's checkout does not support post-purchase extensions yet; try another development store or contact Shoplazza support"
	}
	if strings.Contains(text, "EXTENSION_BOUND_TO_OTHER_APP") {
		ex.Detail.Hint = "this extension id belongs to another app: clear the ids under [should-redirect] and [page] in shoplazza.extension.toml to create new ones"
	}
	return ex
}

// writeBackPostPurchaseID stores a deployed id under its role's table
// ([should-redirect] or [page]) in the extension toml, keeping the other keys.
func writeBackPostPurchaseID(root, dir, role, id string) error {
	path := filepath.Join(root, project.ExtensionsDir, dir, "shoplazza.extension.toml")
	var m map[string]any
	if _, err := toml.DecodeFile(path, &m); err != nil {
		return err
	}
	section, _ := m[role].(map[string]any)
	if section == nil {
		section = map[string]any{}
	}
	section["id"] = id
	m[role] = section
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(m); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, buf.Bytes(), 0o644)
}
