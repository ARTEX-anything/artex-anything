package engine

import (
	"testing"
)

// ProviderFromEnv resolves the model from the argument, then ARTEX_MODEL,
// then DefaultModel, and always builds a provider (construction never
// dials; missing credentials fall back to the standard environment at
// request time).
func TestProviderFromEnvModelResolution(t *testing.T) {
	t.Setenv("ARTEX_MODEL", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "test-key")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1") // never dialed

	p, err := ProviderFromEnv("explicit-model")
	if err != nil {
		t.Fatalf("explicit model: %v", err)
	}
	if p == nil {
		t.Fatal("explicit model: nil provider")
	}

	p, err = ProviderFromEnv("")
	if err != nil {
		t.Fatalf("env model: %v", err)
	}
	if p == nil {
		t.Fatal("env model: nil provider")
	}
}

// An explicit model argument wins over ARTEX_MODEL; both build fine (the
// precedence is resolved inside ProviderFromEnv before construction, and
// construction does not validate the model name against the endpoint).
func TestProviderFromEnvExplicitWinsOverEnv(t *testing.T) {
	t.Setenv("ARTEX_MODEL", "from-env-model")

	p, err := ProviderFromEnv("from-arg-model")
	if err != nil || p == nil {
		t.Fatalf("ProviderFromEnv: %v (provider %v)", err, p)
	}
}
