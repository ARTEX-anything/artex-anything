package engine

import (
	"os"

	"github.com/Autumn-27/norma/llm"
)

// DefaultModel is the model used when neither the caller nor ARTEX_MODEL
// names one.
const DefaultModel = "claude-sonnet-5-5"

// ProviderFromEnv builds a norma Anthropic-format provider from the
// environment: ANTHROPIC_AUTH_TOKEN (key), ANTHROPIC_BASE_URL (endpoint),
// with the model taken from the argument, then ARTEX_MODEL, then
// DefaultModel. MaxRetries 3 (norma's pre-stream establishment retry).
func ProviderFromEnv(model string) (llm.Provider, error) {
	if model == "" {
		model = os.Getenv("ARTEX_MODEL")
	}
	if model == "" {
		model = DefaultModel
	}
	return llm.NewProvider(llm.Config{
		Format:     llm.FormatAnthropic,
		APIKey:     os.Getenv("ANTHROPIC_AUTH_TOKEN"),
		BaseURL:    os.Getenv("ANTHROPIC_BASE_URL"),
		Model:      model,
		MaxRetries: 3,
	})
}
