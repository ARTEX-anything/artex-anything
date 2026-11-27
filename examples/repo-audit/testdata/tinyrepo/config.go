package tinyaudit

import (
	"os"
)

// defaultConfigPath is where LoadConfig reads the application configuration.
//
// KNOWN ISSUE (documentation-accuracy): README.md documents an APP_CONFIG
// environment variable as the way to point the app at a config file; the
// code ignores any such variable and always uses this hardcoded path.
const defaultConfigPath = "/etc/tinyaudit/config.yaml"

// LoadConfig reads the configuration from defaultConfigPath.
//
// KNOWN ISSUE (error-handling): the read error is swallowed into an empty
// branch, so a missing or unreadable config file silently yields an empty
// config instead of an error.
func LoadConfig() map[string]string {
	cfg := map[string]string{}
	data, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		// (intentionally empty: the failure is swallowed)
	}
	_ = data // KNOWN ISSUE (dead-code): data is read but never parsed into cfg.
	return cfg
}
