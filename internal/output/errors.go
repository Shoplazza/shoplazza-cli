package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const serverErrorMessage = "The server encountered an internal error. Please contact Shoplazza staff."

// ExitError is a structured error carrying an exit code and an optional
// JSON-serialisable detail block. RunE functions return ExitError (via Errorf /
// ErrWithHint) so the root command can write a JSON envelope to stderr and exit
// with the right code; bare fmt.Errorf breaks the agent-parsable contract.
type ExitError struct {
	Code   int
	Detail *ErrDetail
	Err    error // optional wrapped cause (for errors.Is/As)
}

func (e *ExitError) Error() string {
	if e.Detail != nil {
		return e.Detail.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit %d", e.Code)
}

func (e *ExitError) Unwrap() error { return e.Err }

// WithField attaches a domain-specific extra field at the top level of the
// "error" JSON object, for payloads that don't fit the well-known schema.
// Returns the receiver for chaining.
func (e *ExitError) WithField(key string, value any) *ExitError {
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	if e.Detail.Extra == nil {
		e.Detail.Extra = map[string]any{}
	}
	e.Detail.Extra[key] = value
	return e
}

// WithHint sets the envelope hint, returning the receiver for chaining.
func (e *ExitError) WithHint(hint string) *ExitError {
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	e.Detail.Hint = hint
	return e
}

// WithSubtype sets the stable machine-branchable subtype, returning the
// receiver for chaining.
func (e *ExitError) WithSubtype(subtype string) *ExitError {
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	e.Detail.Subtype = subtype
	return e
}

// WithParam names the offending flag/parameter, returning the receiver for
// chaining.
func (e *ExitError) WithParam(param string) *ExitError {
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	e.Detail.Param = param
	return e
}

// WithEndpoint attaches the failing request's method + path to the error's
// detail block. A no-op when both are empty; returns the receiver for chaining.
func (e *ExitError) WithEndpoint(method, path string) *ExitError {
	if method == "" && path == "" {
		return e
	}
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	if e.Detail.Detail == nil {
		e.Detail.Detail = &ErrorContext{}
	}
	e.Detail.Detail.Method = method
	e.Detail.Detail.Path = path
	return e
}

// WithRequestID attaches the request id to error.detail; no-op when empty.
func (e *ExitError) WithRequestID(id string) *ExitError {
	if id == "" {
		return e
	}
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	if e.Detail.Detail == nil {
		e.Detail.Detail = &ErrorContext{}
	}
	e.Detail.Detail.RequestID = id
	return e
}

// WithSentRequest names the request on a jq_failed_after_request error.
func WithSentRequest(err error, method, path string, status int, requestID string) error {
	var e *ExitError
	if errors.As(err, &e) && e.Detail != nil && e.Detail.Subtype == SubtypeJQAfterRequest {
		e.WithEndpoint(method, path).WithStatus(status).WithRequestID(requestID)
	}
	return err
}

// WithStatus attaches the HTTP status code to error.detail; no-op when 0.
func (e *ExitError) WithStatus(status int) *ExitError {
	if status == 0 {
		return e
	}
	if e.Detail == nil {
		e.Detail = &ErrDetail{}
	}
	if e.Detail.Detail == nil {
		e.Detail.Detail = &ErrorContext{}
	}
	e.Detail.Detail.StatusCode = status
	return e
}

// Envelope returns the user-facing fields of the error as a map, for test
// introspection; production code uses WriteErrorEnvelope for the wire format.
// Here "code" is the integer exit code (e.Code), distinct from the wire
// format's "code" (the API business-code string ErrDetail.Code).
func (e *ExitError) Envelope() map[string]any {
	out := map[string]any{}
	if e.Detail != nil {
		for k, v := range e.Detail.Extra {
			out[k] = v
		}
		out["type"] = e.Detail.Type
		if e.Detail.Subtype != "" {
			out["subtype"] = e.Detail.Subtype
		}
		if e.Detail.Param != "" {
			out["param"] = e.Detail.Param
		}
		if e.Detail.Message != "" {
			out["message"] = e.Detail.Message
		}
		if e.Detail.Hint != "" {
			out["hint"] = e.Detail.Hint
		}
	}
	out["code"] = e.Code
	return out
}

// Errorf creates an ExitError with the given exit code, error type, and a
// formatted message. If any argument implements error, it is stored as the
// wrapped cause.
func Errorf(code int, errType, format string, args ...any) *ExitError {
	var wrapped error
	for _, a := range args {
		if e, ok := a.(error); ok {
			wrapped = e
			break
		}
	}
	return &ExitError{
		Code:   code,
		Detail: &ErrDetail{Type: errType, Message: fmt.Sprintf(format, args...)},
		Err:    wrapped,
	}
}

// ErrWithHint creates an ExitError with a hint string to guide the user or agent.
func ErrWithHint(code int, errType, msg, hint string) *ExitError {
	return &ExitError{
		Code:   code,
		Detail: &ErrDetail{Type: errType, Message: msg, Hint: hint},
	}
}

// ErrAuth creates an auth-class ExitError (exit code 3).
func ErrAuth(format string, args ...any) *ExitError {
	return Errorf(ExitAuth, TypeAuth, format, args...)
}

// ErrValidation creates a validation-class ExitError (exit code 2).
func ErrValidation(format string, args ...any) *ExitError {
	return Errorf(ExitValidation, TypeValidation, format, args...)
}

// ErrNetwork creates a network-class ExitError (exit code 4).
func ErrNetwork(format string, args ...any) *ExitError {
	return Errorf(ExitNetwork, TypeNetwork, format, args...)
}

// ErrInternal creates an internal-class ExitError (exit code 5). Use for
// unexpected client-side failures — request marshal, URL build, response
// parse — that indicate a CLI bug rather than network or remote trouble.
func ErrInternal(format string, args ...any) *ExitError {
	return Errorf(ExitInternal, TypeInternal, format, args...)
}

// Server error codes that a 403 may carry and still mean "your login/scope is
// insufficient". A 403 with any other non-empty code is a business refusal
// (e.g. an extension owned by another store) and is shown as a plain API error.
const (
	codePermissionDenied  = "PermissionDenied"
	codeScopeNotGranted   = "PermissionDenied.ScopeNotGranted"
	codeUnauthorizedClass = "Unauthorized"
)

// forbiddenAccessHint is the hint of a 403 that is not clearly a login
// problem and carries no server hint.
const forbiddenAccessHint = "Check that the app is authorized for this store and the token has the required scope; " +
	"run 'shoplazza auth status' to see the granted scopes."

// isLoginForbidden reports whether a 403 with the given server code should be
// read as a login/scope problem: no code at all (older servers, store APIs) or
// one of the login-class codes.
func isLoginForbidden(code string) bool {
	return code == "" || code == codePermissionDenied || code == codeScopeNotGranted ||
		code == codeUnauthorizedClass || strings.HasPrefix(code, codeUnauthorizedClass+".")
}

// ErrAPI creates an api-class ExitError from a non-2xx store API response: as
// ErrHTTP, except that a 400 "Unauthorized" and a login-class 403 (no code, or
// a login/scope code) are auth-class. Any other 403 stays api-class and shows
// the server's own hint. statusCode + requestID land in error.detail for triage.
func ErrAPI(statusCode int, body, requestID string) *ExitError {
	b := parseAPIErrorBody(body)
	switch {
	case statusCode == 400 && b.Message == "Unauthorized":
		return &ExitError{
			Code: ExitAuth,
			Detail: &ErrDetail{
				Type:    TypeAuth,
				Subtype: SubtypeInvalidToken,
				Code:    b.Code,
				Message: b.Message,
				Hint:    "the store rejected the access token: run 'shoplazza auth login' to log in again, or set a valid SHOPLAZZA_ACCESS_TOKEN if you use one",
				Detail:  newErrorContext(statusCode, requestID),
			},
		}
	case statusCode == 403 && !isLoginForbidden(b.Code):
		// The full set of 403 codes store APIs send is not known, so a
		// business 403 without its own hint still points at access.
		ex := ErrHTTP(statusCode, body, requestID)
		if ex.Detail.Hint == "" {
			ex.Detail.Hint = forbiddenAccessHint
		}
		return ex
	case statusCode == 403:
		msg := b.Message
		if msg == "" {
			msg = fmt.Sprintf("request failed with status %d", statusCode)
		}
		e := &ExitError{
			Code: ExitAuth,
			Detail: &ErrDetail{
				Type:    TypeAuth,
				Code:    b.Code,
				Message: msg,
				Hint:    "Run 'shoplazza auth login --scope <scope> --merge-scopes' to re-authenticate with the needed permission; --merge-scopes keeps the scopes already granted.",
				Detail:  newErrorContext(statusCode, requestID),
			},
		}
		if scopes, ok := strings.CutPrefix(msg, missingScopePrefix); ok && scopes != "" {
			e.Detail.Subtype = SubtypeMissingScope
			e.WithField(requiredScopesField, strings.Split(scopes, ", "))
		}
		return withExtension(e, b.Extension)
	}
	return ErrHTTP(statusCode, body, requestID)
}

// missingScopePrefix precedes the missing scopes in the store's 403 message.
const missingScopePrefix = "access token is missing required scope: "

const requiredScopesField = "required_scopes"

// RequiredScopes returns the missing scopes the store named, or nil.
func (e *ExitError) RequiredScopes() []string {
	if e == nil || e.Detail == nil {
		return nil
	}
	scopes, _ := e.Detail.Extra[requiredScopesField].([]string)
	return scopes
}

// ErrHTTP creates an api-class ExitError from a non-2xx response of a service
// that needs no login, so a 403 stays api-class. The message is the
// server-parsed one, else the raw body (serverErrorMessage for a 5xx). A
// server-supplied hint and extension reference are carried through.
func ErrHTTP(statusCode int, body, requestID string) *ExitError {
	b := parseAPIErrorBody(body)
	msg := b.Message
	ctx := newErrorContext(statusCode, requestID)

	if statusCode >= 500 {
		// Surface the server's own 5xx message; fall back to the generic message
		// only when the body carries none.
		if msg == "" {
			msg = serverErrorMessage
		}
		return withExtension(&ExitError{
			Code:   ExitAPI,
			Detail: &ErrDetail{Type: TypeAPI, Code: b.Code, Message: msg, Hint: b.Hint, Detail: ctx},
		}, b.Extension)
	}

	if msg == "" {
		if msg = strings.TrimSpace(body); msg == "" {
			msg = fmt.Sprintf("request failed with status %d", statusCode)
		}
	}
	return withExtension(&ExitError{
		Code:   ExitAPI,
		Detail: &ErrDetail{Type: TypeAPI, Code: b.Code, Message: msg, Hint: b.Hint, Detail: ctx},
	}, b.Extension)
}

// ExtensionRef names the app extension a server error is about. It is echoed
// as error.extension in the envelope and its name prefixes the message.
type ExtensionRef struct {
	Type   string `json:"type,omitempty"`
	Handle string `json:"handle,omitempty"`
	// ID is a string or a number; kept raw so a large numeric id is neither
	// rounded nor re-formatted.
	ID json.RawMessage `json:"id,omitempty"`
}

// name is the human label of the extension: its handle, else its id.
func (r *ExtensionRef) name() string {
	if r.Handle != "" {
		return r.Handle
	}
	var s string
	if json.Unmarshal(r.ID, &s) == nil {
		return s
	}
	if id := string(r.ID); id != "null" {
		return id
	}
	return ""
}

// withExtension prefixes e's message with the extension name and attaches the
// reference as error.extension. A no-op when ref is nil or names nothing.
func withExtension(e *ExitError, ref *ExtensionRef) *ExitError {
	if ref == nil {
		return e
	}
	name := ref.name()
	if name == "" {
		return e
	}
	label := fmt.Sprintf("extension %q", name)
	if ref.Type != "" {
		label += " (" + ref.Type + ")"
	}
	e.Detail.Message = label + ": " + e.Detail.Message
	return e.WithField("extension", ref)
}

// ErrAPIAuthHint builds an auth-class ExitError from a non-2xx auth/token
// exchange response: like ErrAPI but keeping the auth type and a caller-supplied
// recovery hint alongside the clean server-parsed message + code + status_code.
func ErrAPIAuthHint(statusCode int, body, requestID, hint string) *ExitError {
	b := parseAPIErrorBody(body)
	msg := b.Message
	if msg == "" {
		if msg = strings.TrimSpace(body); msg == "" {
			msg = fmt.Sprintf("request failed with status %d", statusCode)
		}
	}
	return &ExitError{
		Code: ExitAuth,
		Detail: &ErrDetail{
			Type:    TypeAuth,
			Code:    b.Code,
			Message: msg,
			Hint:    hint,
			Detail:  newErrorContext(statusCode, requestID),
		},
	}
}

func newErrorContext(statusCode int, requestID string) *ErrorContext {
	if statusCode == 0 && requestID == "" {
		return nil
	}
	return &ErrorContext{StatusCode: statusCode, RequestID: requestID}
}

// apiErrorBody is the parsed shape of a server error body. Hint and Extension
// are optional; servers that don't send them leave both empty.
type apiErrorBody struct {
	Code      string
	Message   string
	Hint      string
	Extension *ExtensionRef
}

// parseAPIErrorBody pulls a clean human-readable message out of a server error
// body. It recognizes {code,message}, {message}, {error:"..."}, and
// {errors:["a","b"]}, returning the first that's populated, plus the optional
// top-level hint and extension. Empty message when none matches (callers fall
// back to the raw body).
func parseAPIErrorBody(body string) apiErrorBody {
	var env struct {
		Code    string   `json:"code"`
		Message string   `json:"message"`
		Error   string   `json:"error"`
		Errors  []string `json:"errors"`
		// Optional fields are decoded leniently: a body whose hint/extension has
		// an unexpected shape must still yield its code and message.
		Hint      json.RawMessage `json:"hint"`
		Extension json.RawMessage `json:"extension"`
	}
	if err := json.Unmarshal([]byte(body), &env); err == nil {
		out := apiErrorBody{Code: env.Code}
		_ = json.Unmarshal(env.Hint, &out.Hint)
		var ref ExtensionRef
		if json.Unmarshal(env.Extension, &ref) == nil {
			out.Extension = &ref
		}
		switch {
		case env.Message != "":
			out.Message = env.Message
		case env.Error != "":
			out.Message = env.Error
		case len(env.Errors) > 0:
			out.Message = strings.Join(env.Errors, "; ")
		}
		return out
	}
	// Some endpoints return a bare JSON string body (e.g. "Unauthorized").
	// Unwrap it so the message doesn't surface with literal surrounding quotes.
	// Non-JSON plain text falls through to the caller's raw-body fallback.
	var str string
	if err := json.Unmarshal([]byte(body), &str); err == nil && str != "" {
		return apiErrorBody{Message: str}
	}
	return apiErrorBody{}
}

// ErrCanceled reports a prompt the user aborted. Detail is nil, so nothing is
// printed on either stream and only the exit code carries the outcome.
func ErrCanceled() *ExitError { return &ExitError{Code: ExitCanceled} }

// WriteErrorEnvelope serialises err as a JSON ErrorEnvelope and writes it to w.
// A trailing newline is always written. No-op when err.Detail is nil.
func WriteErrorEnvelope(w io.Writer, err *ExitError) {
	if err == nil || err.Detail == nil {
		return
	}
	env := &ErrorEnvelope{OK: false, Error: err.Detail}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if encErr := enc.Encode(env); encErr != nil {
		// Last-resort fallback — should never happen.
		fmt.Fprintf(w, `{"ok":false,"error":{"type":%q,"message":%q}}`+"\n",
			err.Detail.Type, err.Detail.Message)
		return
	}
	_, _ = buf.WriteTo(w)
}
