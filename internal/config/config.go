// Package config reads the AI-API settings from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Mode selects where the upstream data comes from.
//
// AIAPI_MODE is the one switch, with three values:
//
//	mock        saved integration-VM responses, writes simulated in memory
//	live        CB-Tumblebug and AI-App, reads only (every write answers 501)
//	live-write  CB-Tumblebug and AI-App, writes go out (real VMs, CSP cost)
//
// live and live-write both give ModeLive; live-write also sets Actions.
type Mode string

const (
	// ModeMock serves the saved integration-VM responses and simulates node
	// and deployment changes in memory. Nothing is sent upstream.
	ModeMock Mode = "mock"
	// ModeLive calls CB-Tumblebug and AI-App.
	ModeLive Mode = "live"
)

// LiveWrite is the AIAPI_MODE value for live mode with writes on.
const LiveWrite = "live-write"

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

	// Actions lets writes through (create nodes, deploy, control): on with
	// AIAPI_MODE=live-write, and in mock mode (simulated). AIAPI_MODE=live
	// only reads, and every write answers 501.
	Actions bool

	UpstreamTimeout time.Duration
	// MockSpeed scales the simulated waits in mock mode (1 = demo pace).
	MockSpeed float64
	// MockSoldOut lists simulated stock-outs in mock mode
	// (AIAPI_MOCK_SOLD_OUT, comma-separated "specId" or "specId@zone").
	MockSoldOut []string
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
		FixturesDir: env("AIAPI_FIXTURES_DIR", ""),
		Namespace:   env("NS_ID", "gpu-vm"),
		AIAppURL:    env("AIAPP_URL", "http://localhost:8090/aiapp"),
		AIAppToken:  env("AIAPP_AUTH_TOKEN", ""),
		TBURL:       env("TB_URL", "http://localhost:1323/tumblebug"),
		TBUser:      env("TB_API_USERNAME", ""),
		TBPassword:  env("TB_API_PASSWORD", ""),
	}
	switch v := env("AIAPI_MODE", string(ModeMock)); v {
	case string(ModeMock):
		c.Mode, c.Actions = ModeMock, true // simulated, nothing leaves the process
	case string(ModeLive):
		c.Mode = ModeLive
	case LiveWrite:
		c.Mode, c.Actions = ModeLive, true
	default:
		return c, fmt.Errorf("AIAPI_MODE must be mock, live or live-write, got %q", v)
	}
	timeout, err := envFloat("AIAPI_UPSTREAM_TIMEOUT_SECONDS", 30)
	if err != nil {
		return c, err
	}
	c.UpstreamTimeout = time.Duration(timeout * float64(time.Second))
	if c.MockSpeed, err = envFloat("AIAPI_MOCK_SPEED", 1); err != nil {
		return c, err
	}
	for _, v := range strings.Split(env("AIAPI_MOCK_SOLD_OUT", ""), ",") {
		if v = strings.TrimSpace(v); v != "" {
			c.MockSoldOut = append(c.MockSoldOut, v)
		}
	}
	if c.Mode == ModeLive && (c.TBUser == "" || c.TBPassword == "") {
		return c, fmt.Errorf("live mode needs TB_API_USERNAME and TB_API_PASSWORD")
	}
	return c, nil
}
