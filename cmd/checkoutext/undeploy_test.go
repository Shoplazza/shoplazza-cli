package checkoutext

import (
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
)

// undeploy only withdraws this store's private version; the help must not
// promise more and must point at the command that stops it everywhere.
func TestUndeploy_HelpDescribesPrivateScope(t *testing.T) {
	cmd := newCmdUndeploy(&cmdutil.Factory{})
	if strings.Contains(cmd.Long, "stops serving") || strings.Contains(cmd.Long, "no confirmation") {
		t.Errorf("Long still overstates the effect: %q", cmd.Long)
	}
	if !strings.Contains(cmd.Long, "app extension deactivate") {
		t.Errorf("Long should point at app extension deactivate: %q", cmd.Long)
	}
	if !strings.Contains(cmd.Short, "private") {
		t.Errorf("Short = %q", cmd.Short)
	}
}
