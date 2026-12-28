package app

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/fsx"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// newExtensionID returns a random UUID (version 4), the id format the platform
// gives checkout extensions.
func newExtensionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails: crypto/rand aborts the program instead
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// loadCheckoutExtJSON reads extensions/<dir>/extension.json. nil when absent
// (app-flow projects may not have one); validation error when it isn't a JSON
// object. Numbers decode as json.Number so re-marshaling keeps precision.
func loadCheckoutExtJSON(projectRoot, dir string) (map[string]any, *output.ExitError) {
	if projectRoot == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(extensionJSONPath(projectRoot, dir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, output.ErrInternal("extensions/%s/extension.json: %v", dir, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var cfg map[string]any
	if jErr := dec.Decode(&cfg); jErr != nil {
		return nil, output.ErrValidation("extensions/%s/extension.json is malformed: %v", dir, jErr)
	}
	if cfg == nil {
		return nil, output.ErrValidation("extensions/%s/extension.json is malformed: not a JSON object", dir)
	}
	return cfg, nil
}

// buildCheckoutPayload turns cfg into the payload fields of a checkout
// extension the way `checkout push` does: the whole file as extends_fields plus
// the promoted name fields. version/extensionId inside extends_fields carry the
// app-flow values; cfg itself is not mutated. nil cfg yields an empty payload.
func buildCheckoutPayload(cfg map[string]any, version, extID string) (checkoutPayload, *output.ExitError) {
	if cfg == nil {
		return checkoutPayload{}, nil
	}
	m := make(map[string]any, len(cfg)+2)
	maps.Copy(m, cfg)
	m["version"] = version
	m["extensionId"] = extID
	b, err := json.Marshal(m)
	if err != nil {
		return checkoutPayload{}, output.ErrInternal("extension.json: %v", err)
	}
	return checkoutPayload{
		ExtendsFields: string(b),
		TemplateName:  strField(cfg, "templateName", "template_name"),
		ThemeName:     strField(cfg, "themeName", "theme_name"),
		Description:   strField(cfg, "extensionDescription"),
	}, nil
}

// syncExtensionJSONIDs writes the ids of deployed checkout extensions into their
// extension.json: `checkout push` reads only that file. It runs after a
// successful deploy, because a push needs an existing version to commit onto.
// A checkout_post_purchase extension.json is not a `checkout push` input.
func syncExtensionJSONIDs(projectRoot string, deployed []DeployedExt) *output.ExitError {
	for _, d := range deployed {
		if d.Type != "checkout" {
			continue
		}
		cfg, ex := loadCheckoutExtJSON(projectRoot, d.dir)
		if ex != nil {
			return ex
		}
		if cfg == nil || strField(cfg, "extensionId") == d.ExtensionID {
			continue
		}
		if err := writeBackExtensionJSONID(projectRoot, d.dir, d.ExtensionID, cfg); err != nil {
			return output.ErrInternal("the app is deployed, but writing the id back to extensions/%s/extension.json failed: %v", d.dir, err)
		}
	}
	return nil
}

// writeBackExtensionJSONID persists the server-issued id into
// extensions/<dir>/extension.json so a later `checkout push` (which reads only
// that file) commits instead of re-creating a duplicate.
func writeBackExtensionJSONID(projectRoot, dir, id string, cfg map[string]any) error {
	cfg["extensionId"] = id
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(extensionJSONPath(projectRoot, dir), append(b, '\n'), 0o644)
}

func extensionJSONPath(projectRoot, dir string) string {
	return filepath.Join(projectRoot, project.ExtensionsDir, dir, "extension.json")
}

// strField returns the first key in cfg whose value is a non-empty string.
func strField(cfg map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := cfg[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
