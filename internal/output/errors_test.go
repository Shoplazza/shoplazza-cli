package output_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func TestExitErrorMessage(t *testing.T) {
	err := output.Errorf(output.ExitAuth, "auth", "token expired for %s", "store.myshoplazza.com")
	if err.Code != output.ExitAuth {
		t.Errorf("Code = %d, want %d", err.Code, output.ExitAuth)
	}
	if !strings.Contains(err.Error(), "token expired") {
		t.Errorf("Error() = %q, want to contain 'token expired'", err.Error())
	}
}

func TestErrWithHint(t *testing.T) {
	err := output.ErrWithHint(output.ExitValidation, "validation", "missing flag", "use --store <domain>")
	if err.Detail.Hint != "use --store <domain>" {
		t.Errorf("Hint = %q, want 'use --store <domain>'", err.Detail.Hint)
	}
	if err.Code != output.ExitValidation {
		t.Errorf("Code = %d, want %d", err.Code, output.ExitValidation)
	}
}

func TestWriteErrorEnvelope_JSON(t *testing.T) {
	err := output.ErrWithHint(output.ExitAuth, "auth", "session expired", "run auth login again")
	var buf bytes.Buffer
	output.WriteErrorEnvelope(&buf, err)

	var env map[string]any
	if jsonErr := json.Unmarshal(buf.Bytes(), &env); jsonErr != nil {
		t.Fatalf("envelope is not valid JSON: %v\nbody: %s", jsonErr, buf.String())
	}
	if ok, _ := env["ok"].(bool); ok {
		t.Error("ok should be false")
	}
	errObj, _ := env["error"].(map[string]any)
	if errObj["type"] != "auth" {
		t.Errorf("error.type = %v, want 'auth'", errObj["type"])
	}
	if errObj["message"] != "session expired" {
		t.Errorf("error.message = %v, want 'session expired'", errObj["message"])
	}
	if errObj["hint"] != "run auth login again" {
		t.Errorf("error.hint = %v, want 'run auth login again'", errObj["hint"])
	}
}

func TestWriteErrorEnvelope_DoesNotHTMLEscape(t *testing.T) {
	err := output.ErrWithHint(output.ExitValidation, "validation", "missing flag", "pass --id <extensionId> or run inside extensions/<id>/")
	var buf bytes.Buffer
	output.WriteErrorEnvelope(&buf, err)
	raw := buf.String()
	if strings.Contains(raw, "\\u003c") || strings.Contains(raw, "\\u003e") {
		t.Errorf("envelope must not HTML-escape '<'/'>' to \\u003c/\\u003e: %s", raw)
	}
	if !strings.Contains(raw, "<extensionId>") {
		t.Errorf("envelope should contain the literal hint with <extensionId>: %s", raw)
	}
	// still valid, decodable JSON
	var env map[string]any
	if jsonErr := json.Unmarshal(buf.Bytes(), &env); jsonErr != nil {
		t.Fatalf("envelope is not valid JSON: %v", jsonErr)
	}
}

func TestWriteErrorEnvelope_NoHint(t *testing.T) {
	err := output.ErrAuth("network timeout")
	var buf bytes.Buffer
	output.WriteErrorEnvelope(&buf, err)

	var env map[string]any
	if jsonErr := json.Unmarshal(buf.Bytes(), &env); jsonErr != nil {
		t.Fatalf("not valid JSON: %v", jsonErr)
	}
	errObj, _ := env["error"].(map[string]any)
	// hint should be absent when empty
	if _, hasHint := errObj["hint"]; hasHint {
		t.Error("hint field should not appear when empty")
	}
}

func TestExitErrorWraps(t *testing.T) {
	cause := errors.New("dial tcp: connection refused")
	err := output.ErrNetwork("cannot reach API: %v", cause)
	if !errors.Is(err, cause) {
		t.Error("errors.Is should find the wrapped cause")
	}
}

// TestErrAPI_5xxPassesThroughMessage: a 5xx error surfaces the server's OWN
// message unchanged (no masking), so an openapi 500 like
// {"code":"ServerError","message":"..."} reaches the user verbatim. The generic
// "contact staff" message is used ONLY when the body carries no message.
func TestErrAPI_5xxPassesThroughMessage(t *testing.T) {
	for _, status := range []int{500, 502, 503} {
		err := output.ErrAPI(status, `{"code":"ServerError","message":"db is down"}`, "req-1")
		if err.Code != output.ExitAPI {
			t.Errorf("status %d: Code = %d, want %d", status, err.Code, output.ExitAPI)
		}
		if err.Detail.Message != "db is down" {
			t.Errorf("status %d: Message = %q, want server message passed through verbatim", status, err.Detail.Message)
		}
		if err.Detail.Detail == nil || err.Detail.Detail.StatusCode != status {
			t.Errorf("status %d: status code not preserved in detail: %+v", status, err.Detail.Detail)
		}
		if err.Detail.Hint != "" {
			t.Errorf("status %d: expected no hint, got %q", status, err.Detail.Hint)
		}
	}
}

// TestErrAPI_5xxEmptyBodyFallsBackToGeneric: when a 5xx carries no usable
// message, fall back to the generic "contact staff" message rather than an
// empty string.
func TestErrAPI_5xxEmptyBodyFallsBackToGeneric(t *testing.T) {
	for _, body := range []string{``, `{}`, `{"code":"ServerError"}`, `{"message":""}`} {
		err := output.ErrAPI(500, body, "")
		if !strings.Contains(err.Detail.Message, "Please contact Shoplazza staff") {
			t.Errorf("empty 5xx body %q: Message = %q, want generic fallback", body, err.Detail.Message)
		}
	}
}

// TestWithEndpoint_RendersInDetail verifies the failing endpoint (method+path)
// lands in the error.detail block, so a 500 self-identifies which request broke.
func TestWithEndpoint_RendersInDetail(t *testing.T) {
	err := output.ErrAPI(500, `{"code":"ServerError"}`, "").
		WithEndpoint("GET", "/openapi/2026-01/themes/task/abc")
	if err.Detail.Detail == nil {
		t.Fatal("detail context is nil")
	}
	if err.Detail.Detail.Method != "GET" || err.Detail.Detail.Path != "/openapi/2026-01/themes/task/abc" {
		t.Errorf("endpoint not in detail: %+v", err.Detail.Detail)
	}
	// And it must survive serialization into the wire envelope (parse it back
	// so we don't depend on the encoder's whitespace/indentation).
	var buf bytes.Buffer
	output.WriteErrorEnvelope(&buf, err)
	var env struct {
		Error struct {
			Detail struct {
				StatusCode int    `json:"status_code"`
				Method     string `json:"method"`
				Path       string `json:"path"`
			} `json:"detail"`
		} `json:"error"`
	}
	if e := json.Unmarshal(buf.Bytes(), &env); e != nil {
		t.Fatalf("envelope is not valid JSON: %v\n%s", e, buf.String())
	}
	d := env.Error.Detail
	if d.StatusCode != 500 || d.Method != "GET" || d.Path != "/openapi/2026-01/themes/task/abc" {
		t.Errorf("envelope detail = %+v, want {500 GET /openapi/2026-01/themes/task/abc}", d)
	}
}

// TestWithRequestID_RendersInDetail: the request id lands in error.detail even
// on errors built without an HTTP context (200-but-rejected envelopes).
func TestWithRequestID_RendersInDetail(t *testing.T) {
	err := output.Errorf(output.ExitAPI, output.TypeAPI, "INTERNAL_ERROR").
		WithRequestID("req-abc-123")
	if err.Detail.Detail == nil || err.Detail.Detail.RequestID != "req-abc-123" {
		t.Fatalf("request id not in detail: %+v", err.Detail.Detail)
	}
	var buf bytes.Buffer
	output.WriteErrorEnvelope(&buf, err)
	var env struct {
		Error struct {
			Detail struct {
				RequestID string `json:"request_id"`
			} `json:"detail"`
		} `json:"error"`
	}
	if e := json.Unmarshal(buf.Bytes(), &env); e != nil {
		t.Fatalf("envelope is not valid JSON: %v\n%s", e, buf.String())
	}
	if env.Error.Detail.RequestID != "req-abc-123" {
		t.Errorf("envelope detail request_id = %q, want req-abc-123", env.Error.Detail.RequestID)
	}
}

// TestWithRequestID_NoopWhenEmpty: an empty id must not fabricate a detail block.
func TestWithRequestID_NoopWhenEmpty(t *testing.T) {
	err := output.ErrValidation("bad input").WithRequestID("")
	if err.Detail != nil && err.Detail.Detail != nil {
		t.Errorf("empty request id should not create a detail context: %+v", err.Detail.Detail)
	}
}

// TestWithEndpoint_NoopWhenEmpty: enrichment with empty method+path must not
// fabricate an empty detail block (keeps non-HTTP errors clean).
func TestWithEndpoint_NoopWhenEmpty(t *testing.T) {
	err := output.ErrValidation("bad input").WithEndpoint("", "")
	if err.Detail != nil && err.Detail.Detail != nil {
		t.Errorf("empty endpoint should not create a detail context: %+v", err.Detail.Detail)
	}
}

func TestErrAPI_Non5xxCleanMessage(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"errors array", `{"errors":["Scopes is required"]}`, "Scopes is required"},
		{"errors joined", `{"errors":["a","b"]}`, "a; b"},
		{"message field", `{"message":"bad request"}`, "bad request"},
		{"error field", `{"error":"nope"}`, "nope"},
		{"raw fallback", `plain text boom`, "plain text boom"},
		{"bare json string", `"Unauthorized"`, "Unauthorized"},
		{"bare json string trailing newline", "\"Unauthorized\"\n", "Unauthorized"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := output.ErrAPI(422, c.body, "")
			if err.Detail.Message != c.want {
				t.Errorf("Message = %q, want %q", err.Detail.Message, c.want)
			}
			if strings.Contains(err.Detail.Message, "http request failed") {
				t.Errorf("raw wrapper leaked: %q", err.Detail.Message)
			}
			if err.Detail.Hint != "" {
				t.Errorf("expected no hint, got %q", err.Detail.Hint)
			}
		})
	}
}

// ErrHTTP is ErrAPI without the store-auth reading of 403: for a service the
// login has nothing to do with, a 403 stays api-class with no re-login hint.
func TestErrHTTP_403StaysAPIClass(t *testing.T) {
	err := output.ErrHTTP(403, `{"code":"blocked","message":"denied by the edge"}`, "req-9")
	if err.Code != output.ExitAPI || err.Detail.Type != output.TypeAPI {
		t.Errorf("code/type = %d/%s, want api", err.Code, err.Detail.Type)
	}
	if err.Detail.Hint != "" || err.Detail.Code != "blocked" || err.Detail.Message != "denied by the edge" {
		t.Errorf("detail = %+v", err.Detail)
	}
	if ctx := err.Detail.Detail; ctx == nil || ctx.StatusCode != 403 || ctx.RequestID != "req-9" {
		t.Errorf("context = %+v", ctx)
	}
}

func TestWithStatus(t *testing.T) {
	err := output.ErrValidation("bad").WithStatus(400)
	if err.Detail.Detail == nil || err.Detail.Detail.StatusCode != 400 {
		t.Errorf("status not attached: %+v", err.Detail.Detail)
	}
	if plain := output.ErrValidation("bad").WithStatus(0); plain.Detail.Detail != nil {
		t.Errorf("status 0 should not create a detail context: %+v", plain.Detail.Detail)
	}
}

func TestErrAPI_Classes(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantCode    int
		wantSubtype string
		wantMessage string
		wantHint    string
	}{
		{"400 Unauthorized", 400, `"Unauthorized"`, output.ExitAuth, "invalid_token", "Unauthorized", "shoplazza auth login"},
		{"400 other message", 400, `{"message":"bad input"}`, output.ExitAPI, "", "bad input", ""},
		{"403 empty object", 403, `{}`, output.ExitAuth, "", "request failed with status 403", "--merge-scopes"},
		{"403 empty body", 403, ``, output.ExitAuth, "", "request failed with status 403", "--merge-scopes"},
		{"403 with reason", 403, `{"code":"PermissionDenied","message":"oauth error by Cli-Partner-Token"}`, output.ExitAuth, "", "oauth error by Cli-Partner-Token", "--merge-scopes"},
		{"403 naming the scope", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: write_product"}`, output.ExitAuth, "missing_scope", "access token is missing required scope: write_product", "shoplazza auth login"},
		{"404 empty body", 404, ``, output.ExitAPI, "", "request failed with status 404", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := output.ErrAPI(c.status, c.body, "req-1")
			if err.Code != c.wantCode || err.Detail.Subtype != c.wantSubtype || err.Detail.Message != c.wantMessage {
				t.Fatalf("code/subtype/message = %d/%q/%q, want %d/%q/%q", err.Code, err.Detail.Subtype, err.Detail.Message, c.wantCode, c.wantSubtype, c.wantMessage)
			}
			if c.wantHint == "" && err.Detail.Hint != "" || !strings.Contains(err.Detail.Hint, c.wantHint) {
				t.Errorf("hint = %q, want it to contain %q", err.Detail.Hint, c.wantHint)
			}
			if ctx := err.Detail.Detail; ctx == nil || ctx.StatusCode != c.status || ctx.RequestID != "req-1" {
				t.Errorf("context = %+v", ctx)
			}
		})
	}
}

func TestErrAPI_RequiredScopes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"one scope", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: write_product"}`, "write_product"},
		{"several scopes", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: read_finance, write_order"}`, "read_finance write_order"},
		{"no scope after the prefix", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: "}`, ""},
		{"another reason", 403, `{"code":"PermissionDenied","message":"check if a store is a new marketing store"}`, ""},
		{"no reason", 403, `{}`, ""},
		{"not a 403", 400, `{"code":"PermissionDenied","message":"access token is missing required scope: write_product"}`, ""},
		{"extension named", 403, `{"code":"PermissionDenied","message":"access token is missing required scope: write_product","extension":{"handle":"x"}}`, "write_product"},
		{"business 403 code", 403, `{"code":"PermissionDenied.ExtensionNotOwned","message":"access token is missing required scope: write_product"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := strings.Join(output.ErrAPI(c.status, c.body, "").RequiredScopes(), " "); got != c.want {
				t.Errorf("RequiredScopes() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestErrAPIAuthHint(t *testing.T) {
	const hint = "run 'shoplazza auth login -s --scope' or 'shoplazza store use -s' to re-authenticate"
	body := `{"code":"session_not_found","errors":["store not found: ssa.stg.myshoplaza.com"]}`
	err := output.ErrAPIAuthHint(404, body, "req-auth-1", hint)

	if err.Code != output.ExitAuth {
		t.Errorf("Code = %d, want ExitAuth", err.Code)
	}
	if err.Detail.Type != output.TypeAuth {
		t.Errorf("Type = %q, want auth", err.Detail.Type)
	}
	if err.Detail.Code != "session_not_found" {
		t.Errorf("Code = %q, want session_not_found", err.Detail.Code)
	}
	if err.Detail.Message != "store not found: ssa.stg.myshoplaza.com" {
		t.Errorf("Message = %q, want clean parsed message", err.Detail.Message)
	}
	if strings.Contains(err.Detail.Message, "http request failed") {
		t.Errorf("raw wrapper leaked: %q", err.Detail.Message)
	}
	if err.Detail.Hint != hint {
		t.Errorf("Hint = %q, want preserved hint", err.Detail.Hint)
	}
	if err.Detail.Detail == nil || err.Detail.Detail.StatusCode != 404 {
		t.Errorf("Detail.StatusCode = %v, want 404", err.Detail.Detail)
	}
	if err.Detail.Detail == nil || err.Detail.Detail.RequestID != "req-auth-1" {
		t.Errorf("Detail.RequestID = %v, want req-auth-1", err.Detail.Detail)
	}
}

func TestExitCodes(t *testing.T) {
	cases := []struct {
		fn   *output.ExitError
		code int
	}{
		{output.ErrAuth("x"), output.ExitAuth},
		{output.ErrValidation("x"), output.ExitValidation},
		{output.ErrNetwork("x"), output.ExitNetwork},
	}
	for _, c := range cases {
		if c.fn.Code != c.code {
			t.Errorf("got code %d, want %d", c.fn.Code, c.code)
		}
	}
}

func TestErrInternal_ExitCodeAndMessage(t *testing.T) {
	err := output.ErrInternal("unexpected marshal failure: %v", "boom")
	if err.Code != output.ExitInternal {
		t.Errorf("code = %d, want %d (ExitInternal)", err.Code, output.ExitInternal)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Errorf("message should contain 'boom': %s", err.Error())
	}
}

// A 403 is a login problem only when it carries no code or a login/scope code;
// any other code (e.g. an extension created by another store) is a business
// refusal shown as an api error with the server's own hint, else a hint to
// check the app's access.
func TestErrAPI_403Classification(t *testing.T) {
	const reLogin = "Run 'shoplazza auth login --scope <scope> --merge-scopes' to re-authenticate with the needed permission; --merge-scopes keeps the scopes already granted."
	const accessHint = "Check that the app is authorized for this store and the token has the required scope; " +
		"run 'shoplazza auth status' to see the granted scopes."
	cases := []struct {
		name     string
		body     string
		wantExit int
		wantType string
		wantHint string
	}{
		{"no code", `{"message":"forbidden"}`, output.ExitAuth, output.TypeAuth, reLogin},
		{"empty body", ``, output.ExitAuth, output.TypeAuth, reLogin},
		{"generic PermissionDenied", `{"code":"PermissionDenied","message":"forbidden"}`, output.ExitAuth, output.TypeAuth, reLogin},
		{"scope not granted", `{"code":"PermissionDenied.ScopeNotGranted","message":"missing scope"}`, output.ExitAuth, output.TypeAuth, reLogin},
		{"unauthorized class", `{"code":"Unauthorized.InvalidToken","message":"bad token"}`, output.ExitAuth, output.TypeAuth, reLogin},
		{"server hint ignored on login 403", `{"code":"PermissionDenied","message":"forbidden","hint":"x"}`, output.ExitAuth, output.TypeAuth, reLogin},
		{"extension not owned", `{"code":"PermissionDenied.ExtensionNotOwned","message":"extension belongs to another store","hint":"run app dev on the store that created it, or recreate the extension"}`,
			output.ExitAPI, output.TypeAPI, "run app dev on the store that created it, or recreate the extension"},
		{"other business code without hint points at access", `{"code":"b_invalid_request","message":"session expired"}`, output.ExitAPI, output.TypeAPI, accessHint},
		{"store api app not allowed", `{"code":"PermissionDenied.AppNotAllow","message":"app not allowed"}`, output.ExitAPI, output.TypeAPI, accessHint},
		{"store api token and app mismatch", `{"code":"PermissionDenied.ParamsNotMatch","message":"params not match"}`, output.ExitAPI, output.TypeAPI, accessHint},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := output.ErrAPI(403, c.body, "req-1")
			if err.Code != c.wantExit || err.Detail.Type != c.wantType {
				t.Errorf("exit/type = %d/%s, want %d/%s", err.Code, err.Detail.Type, c.wantExit, c.wantType)
			}
			if err.Detail.Hint != c.wantHint {
				t.Errorf("Hint = %q, want %q", err.Detail.Hint, c.wantHint)
			}
			if ctx := err.Detail.Detail; ctx == nil || ctx.StatusCode != 403 || ctx.RequestID != "req-1" {
				t.Errorf("context = %+v", ctx)
			}
		})
	}
}

// Optional hint / extension fields from the server: the hint is surfaced, the
// extension name prefixes the message and the reference lands in
// error.extension; when absent, behaviour is unchanged.
func TestErrAPI_HintAndExtension(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantMsg     string
		wantHint    string
		wantCode    string
		wantExtJSON string // "" = no error.extension
	}{
		{"422 with extension and hint", 422,
			`{"code":"UnprocessableEntity.ExtensionPublishFailed","message":"publish failed","hint":"fix it","extension":{"type":"checkout","handle":"my-ext","id":"e-1"}}`,
			`extension "my-ext" (checkout): publish failed`, "fix it", "UnprocessableEntity.ExtensionPublishFailed",
			`{"type":"checkout","handle":"my-ext","id":"e-1"}`},
		{"404 extension without handle uses id", 404,
			`{"code":"ResourceNotFound.ExtensionVersion","message":"version not found","extension":{"type":"function","id":123456789012345678}}`,
			`extension "123456789012345678" (function): version not found`, "", "ResourceNotFound.ExtensionVersion",
			`{"type":"function","id":123456789012345678}`},
		{"5xx keeps server message and extension", 500,
			`{"code":"UnknownError","message":"boom","extension":{"handle":"fn-a"}}`,
			`extension "fn-a": boom`, "", "UnknownError", `{"handle":"fn-a"}`},
		{"403 not owned names extension", 403,
			`{"code":"PermissionDenied.ExtensionNotOwned","message":"not owned","hint":"h","extension":{"type":"theme","handle":"t-ext","id":"x"}}`,
			`extension "t-ext" (theme): not owned`, "h", "PermissionDenied.ExtensionNotOwned",
			`{"type":"theme","handle":"t-ext","id":"x"}`},
		{"old server: no new fields", 422, `{"code":"UnprocessableEntity","message":"bad"}`, "bad", "", "UnprocessableEntity", ""},
		{"null extension ignored", 422, `{"message":"bad","extension":null}`, "bad", "", "", ""},
		{"empty extension ignored", 422, `{"message":"bad","extension":{}}`, "bad", "", "", ""},
		{"null id ignored", 422, `{"message":"bad","extension":{"id":null}}`, "bad", "", "", ""},
		{"malformed hint/extension still parse message", 422, `{"code":"X","message":"bad","hint":1,"extension":"oops"}`, "bad", "", "X", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := output.ErrAPI(c.status, c.body, "")
			if err.Detail.Message != c.wantMsg {
				t.Errorf("Message = %q, want %q", err.Detail.Message, c.wantMsg)
			}
			if err.Detail.Hint != c.wantHint {
				t.Errorf("Hint = %q, want %q", err.Detail.Hint, c.wantHint)
			}
			if err.Detail.Code != c.wantCode {
				t.Errorf("Code = %q, want %q", err.Detail.Code, c.wantCode)
			}
			var buf bytes.Buffer
			output.WriteErrorEnvelope(&buf, err)
			var env struct {
				Error map[string]json.RawMessage `json:"error"`
			}
			if jsonErr := json.Unmarshal(buf.Bytes(), &env); jsonErr != nil {
				t.Fatalf("envelope not JSON: %v\n%s", jsonErr, buf.String())
			}
			got := string(env.Error["extension"])
			if c.wantExtJSON == "" {
				if got != "" {
					t.Errorf("error.extension = %s, want absent", got)
				}
				return
			}
			var compact bytes.Buffer
			if cErr := json.Compact(&compact, env.Error["extension"]); cErr != nil {
				t.Fatalf("compact: %v", cErr)
			}
			if compact.String() != c.wantExtJSON {
				t.Errorf("error.extension = %s, want %s", compact.String(), c.wantExtJSON)
			}
		})
	}
}
