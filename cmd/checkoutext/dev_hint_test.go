package checkoutext

import (
	"strings"
	"testing"
)

func TestLocalExtensionHint_NamesTheSwitch(t *testing.T) {
	if !strings.Contains(localExtensionHint, "localStorage.setItem('LOCAL_EXTENSION', 'true')") {
		t.Fatalf("hint must show how to turn on LOCAL_EXTENSION: %q", localExtensionHint)
	}
}
