// Package config reads the AI-API settings from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Mode selects where the upstream data comes from.
type Mode string

const (
	// ModeMock serves the saved integration-VM responses and simulates node
	// and deployment changes in memory. Nothing is sent upstream.
	ModeMock Mode = "mock"
	// ModeLive calls CB-Tumblebug and AI-App.
	ModeLive Mode = "live"
)

type Config struct {
	Addr        string
	Mode        Mode
	FixturesDir string
	// Namespace is the CB-Tumblebug namespace used when a request names none.
	Namespace string

	AIAppURL   string
	AIAppToken string

	TBURL      string
	TBUser     string
	TBPassword string

	// Actions lets live mode change state (create nodes, deploy, control).
	// Off by default: live mode then only reads, and every write answers 501.
	// Mock mode always simulates writes.
	Actions bool

	UpstreamTimeout time.Duration
	// MockSpeed scales the simulated waits in mock mode (1 = demo pace).
	MockSpeed float64
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envFloat(key string, def float64) (float64, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return f, nil
}

// Load reads the configuration and validates it.
func Load() (Config, error) {
	c := Config{
		Addr:        env("AIAPI_ADDR", ":8081"),
		Mode:        Mode(env("AIAPI_MODE", string(ModeMock))),
		FixturesDir: env("AIAPI_FIXTURES_DIR", ""),
		Namespace:   env("NS_ID", "gpu-vm"),
		AIAppURL:    env("AIAPP_URL", "http://localhost:8090/aiapp"),
		AIAppToken:  env("AIAPP_AUTH_TOKEN", ""),
		TBURL:       env("TB_URL", "http://localhost:1323/tumblebug"),
		TBUser:      env("TB_API_USERNAME", ""),
		TBPassword:  env("TB_API_PASSWORD", ""),
	}
	switch v := env("AIAPI_ACTIONS", "false"); v {
	case "true", "1":
		c.Actions = true
	case "false", "0":
	default:
		return c, fmt.Errorf("AIAPI_ACTIONS must be true or false, got %q", v)
	}
	timeout, err := envFloat("AIAPI_UPSTREAM_TIMEOUT_SECONDS", 30)
	if err != nil {
		return c, err
	}
	c.UpstreamTimeout = time.Duration(timeout * float64(time.Second))
	if c.MockSpeed, err = envFloat("AIAPI_MOCK_SPEED", 1); err != nil {
		return c, err
	}
	switch c.Mode {
	case ModeMock, ModeLive:
	default:
		return c, fmt.Errorf("AIAPI_MODE must be mock or live, got %q", c.Mode)
	}
	if c.Mode == ModeLive && (c.TBUser == "" || c.TBPassword == "") {
		return c, fmt.Errorf("live mode needs TB_API_USERNAME and TB_API_PASSWORD")
	}
	if c.Mode == ModeMock {
		c.Actions = true // simulated, nothing leaves the process
	}
	return c, nil
}
