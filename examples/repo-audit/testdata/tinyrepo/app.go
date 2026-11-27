package tinyaudit

// RunApp loads the configuration and fetches the welcome metrics document.
//
// KNOWN ISSUE (test-coverage): RunApp orchestrates LoadConfig and Fetch and
// has no test of any kind, so the repository's only execution path is
// exercised exclusively in production.
func RunApp(metricsURL string) (map[string]any, error) {
	cfg := LoadConfig()
	out := map[string]any{}
	if err := Fetch(metricsURL, &out); err != nil {
		return nil, err
	}
	if region, ok := cfg["region"]; ok {
		out["region"] = region
	}
	return out, nil
}
