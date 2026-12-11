package app

import (
	"errors"
	"net"
	"regexp"
	"strings"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// apiOrInternal maps a client error to an ExitError: *client.HTTPError becomes
// an API-class error (naming the failing endpoint), a transport-level net.Error
// becomes a network-class error, and anything else becomes an internal error.
func apiOrInternal(err error) *output.ExitError {
	var he *client.HTTPError
	if errors.As(err, &he) {
		return output.ErrAPI(he.StatusCode, he.Body, he.RequestID).WithEndpoint(he.Method, he.Path)
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return output.ErrNetwork("%v", err)
	}
	return output.ErrInternal("%v", err)
}

const codeFunctionNotAdoptable = "FunctionNotAdoptable"

// GenerateVersionError hints the extension dirs to clear on FunctionNotAdoptable.
func GenerateVersionError(err error, locals []LocalExt) *output.ExitError {
	ex := apiOrInternal(err)
	if ex.Detail == nil || ex.Detail.Code != codeFunctionNotAdoptable {
		return ex
	}
	var named, withID []string
	for _, l := range locals {
		if l.Type != "function" || l.ExtensionID == "" {
			continue
		}
		withID = append(withID, "extensions/"+l.Dir)
		if containsID(ex.Detail.Message, l.ExtensionID) {
			named = append(named, "extensions/"+l.Dir)
		}
	}
	dirs := named
	if len(dirs) == 0 {
		dirs = withID
	}
	if len(dirs) == 0 {
		dirs = []string{"extensions/<dir>"}
	}
	return ex.WithHint("the function id is not one of this app's functions: delete the id from the " +
		strings.Join(dirs, ", ") + " config to create a new function instead")
}

func containsID(msg, id string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(id) + `([^A-Za-z0-9_-]|$)`).MatchString(msg)
}
