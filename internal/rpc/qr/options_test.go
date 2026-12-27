package qr

import "testing"

func TestOptionsFromEnvBaseURL(t *testing.T) {
	t.Setenv("AIM_QR_BASE_URL", "https://im.alsoapp.com")
	t.Setenv("AIMENV_AIM_QR_BASE_URL", "https://env.alsoapp.com")
	if got := OptionsFromEnv(Options{}).BaseURL; got != "https://im.alsoapp.com" {
		t.Fatalf("BaseURL = %q, want plain env value", got)
	}

	t.Setenv("AIM_QR_BASE_URL", "")
	if got := OptionsFromEnv(Options{}).BaseURL; got != "https://env.alsoapp.com" {
		t.Fatalf("BaseURL = %q, want AIMENV fallback", got)
	}

	if got := OptionsFromEnv(Options{BaseURL: "https://explicit.example.com"}).BaseURL; got != "https://explicit.example.com" {
		t.Fatalf("explicit BaseURL overridden: %q", got)
	}
}
