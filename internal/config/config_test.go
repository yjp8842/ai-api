package config

import "testing"

func TestLoadMode(t *testing.T) {
	cases := []struct {
		mode        string
		wantMode    Mode
		wantActions bool
	}{
		{"", ModeMock, true}, // default: mock, writes simulated
		{"mock", ModeMock, true},
		{"live", ModeLive, false},
		{"live-write", ModeLive, true},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("AIAPI_MODE", tc.mode)
			t.Setenv("TB_API_USERNAME", "user")
			t.Setenv("TB_API_PASSWORD", "pass")
			c, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if c.Mode != tc.wantMode || c.Actions != tc.wantActions {
				t.Errorf("AIAPI_MODE=%q: mode %q actions %v, want %q %v", tc.mode, c.Mode, c.Actions, tc.wantMode, tc.wantActions)
			}
		})
	}
}

func TestLoadRejects(t *testing.T) {
	t.Run("unknown mode", func(t *testing.T) {
		t.Setenv("AIAPI_MODE", "write")
		if _, err := Load(); err == nil {
			t.Error("AIAPI_MODE=write: want an error")
		}
	})
	t.Run("live-write without Tumblebug account", func(t *testing.T) {
		t.Setenv("AIAPI_MODE", "live-write")
		t.Setenv("TB_API_USERNAME", "")
		t.Setenv("TB_API_PASSWORD", "")
		if _, err := Load(); err == nil {
			t.Error("want an error without TB_API_USERNAME and TB_API_PASSWORD")
		}
	})
}
