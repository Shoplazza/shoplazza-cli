package themecmd

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/interact"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/env"
)

// TestResolveThemeID pins the precedence: explicit flag > environment theme= >
// (interactive pick). Non-interactively with nothing to go on it returns "" so
// theme.RequireThemeID emits the structured "required" error.
func TestResolveThemeID(t *testing.T) {
	f := &cmdutil.Factory{} // nil IOStreams → non-interactive

	// explicit flag wins over the environment.
	got, err := resolveThemeID(context.Background(), f, resolvedStore{Env: env.Environment{Theme: "env-theme"}}, "flag-theme")
	if err != nil || got != "flag-theme" {
		t.Fatalf("explicit flag: got %q, %v", got, err)
	}

	// environment theme= fills an unset flag.
	got, err = resolveThemeID(context.Background(), f, resolvedStore{Env: env.Environment{Theme: "env-theme"}}, "")
	if err != nil || got != "env-theme" {
		t.Fatalf("env theme: got %q, %v", got, err)
	}

	// nothing set, non-interactive → "" (no prompt, no network).
	got, err = resolveThemeID(context.Background(), f, resolvedStore{}, "")
	if err != nil || got != "" {
		t.Fatalf("empty non-interactive: got %q, %v", got, err)
	}
}

// TestDigThemes covers the list-response shapes the picker tolerates.
func TestDigThemes(t *testing.T) {
	for _, tc := range []struct {
		name string
		body any
		want []string // ids in order
	}{
		{"top-level themes", map[string]any{"themes": []any{m("1"), m("2")}}, []string{"1", "2"}},
		{"data.themes", map[string]any{"data": map[string]any{"themes": []any{m("3")}}}, []string{"3"}},
		{"data array", map[string]any{"data": []any{m("4")}}, []string{"4"}},
		{"bare array", []any{m("5")}, []string{"5"}},
		{"not a list", map[string]any{"nope": 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arr, _ := digThemes(tc.body)
			var ids []string
			for _, r := range arr {
				ids = append(ids, asString(r["id"]))
			}
			if !reflect.DeepEqual(ids, tc.want) {
				t.Errorf("ids = %v, want %v", ids, tc.want)
			}
		})
	}
}

func m(id string) map[string]any { return map[string]any{"id": id} }

func TestThemeOptions(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"themes":[{"id":"t1","name":"Main","theme_type":"main"}]}}`))
	}))
	defer srv.Close()
	opts, err := themeOptions(context.Background(), client.New(srv.URL))
	want := []interact.Option{{Label: "Main · main", Value: "t1"}}
	if err != nil || path != "/openapi/2027-01/themes" || !reflect.DeepEqual(opts, want) {
		t.Errorf("path %q, opts %v, err %v", path, opts, err)
	}
}

func TestClassifyHTTPErr(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantCode    int
		wantSubtype string
	}{
		{"400 Unauthorized", 400, `"Unauthorized"`, output.ExitAuth, output.SubtypeInvalidToken},
		{"400 bad input", 400, `{"message":"bad input"}`, output.ExitValidation, ""},
		{"403", 403, `{}`, output.ExitAuth, ""},
		{"403 naming the scope", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: write_themes"}`, output.ExitAuth, output.SubtypeMissingScope},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := classifyHTTPErr(&client.HTTPError{StatusCode: c.status, Body: c.body, Method: "PUT", Path: "/openapi/2026-01/themes/t1"}, "t1")
			var ee *output.ExitError
			if !errors.As(err, &ee) || ee.Code != c.wantCode || ee.Detail.Subtype != c.wantSubtype {
				t.Fatalf("got %#v, want exit %d subtype %q", err, c.wantCode, c.wantSubtype)
			}
		})
	}
}

// The poll reads with another scope than the upload writes with, so it can be
// the first request to be refused.
func TestWaitUploadTask_HTTPError(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantCode    int
		wantSubtype string
	}{
		{"403 naming the scope", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: read_themes"}`, output.ExitAuth, output.SubtypeMissingScope},
		{"404", 404, `{"message":"task not found"}`, output.ExitAPI, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			_, err := waitUploadTask(context.Background(), client.New(srv.URL), "t1")
			var ee *output.ExitError
			if !errors.As(err, &ee) || ee.Code != c.wantCode || ee.Detail.Subtype != c.wantSubtype {
				t.Fatalf("got %#v, want exit %d subtype %q", err, c.wantCode, c.wantSubtype)
			}
		})
	}
}
