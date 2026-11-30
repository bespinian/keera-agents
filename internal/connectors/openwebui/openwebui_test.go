package openwebui

import (
	"context"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
)

// The key lets Open WebUI act as anyone in the organisation, so a short one
// is refused.
func TestCheckWantsALongKey(t *testing.T) {
	a := New(connectors.Options{})
	for key, ok := range map[string]bool{"": false, "short": false, strings.Repeat("k", MinKeyLength): true} {
		err := a.Check(context.Background(), connectors.Connection{Secrets: map[string]string{"key": key}})
		if (err == nil) != ok {
			t.Errorf("a key of %d characters: %v", len(key), err)
		}
	}
}
