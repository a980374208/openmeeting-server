package config

import (
	"strings"
	"testing"
)

func TestSigningKeyRequirements(t *testing.T) {
	key := strings.Repeat("a", 32)
	for _, cfg := range []TokenConfig{{}, {Secret: "short"}, {Secret: key, PreviousSecrets: []string{"short"}}} {
		if cfg.ValidateSigningSecrets() == nil {
			t.Fatal("accepted weak signing key")
		}
	}
	if err := (TokenConfig{Secret: key, PreviousSecrets: []string{strings.Repeat("b", 32)}}).ValidateSigningSecrets(); err != nil {
		t.Fatal(err)
	}
}
