package config

import (
	"net/http"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := FromGetenv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:8080" || c.IdleTimeout != 30*time.Minute || c.CookieSameSite != http.SameSiteLaxMode {
		t.Fatalf("неожиданные значения по умолчанию: %+v", c)
	}
	if len(c.AllowedOrigins) != 2 {
		t.Fatalf("origins: %v", c.AllowedOrigins)
	}
}

func TestOriginsValidation(t *testing.T) {
	if _, err := FromGetenv(env(map[string]string{"CORS_ORIGINS": "*"})); err == nil {
		t.Error("* должен быть запрещён")
	}
	if _, err := FromGetenv(env(map[string]string{"CORS_ORIGINS": "localhost:5173"})); err == nil {
		t.Error("origin без схемы должен быть отклонён")
	}
	c, err := FromGetenv(env(map[string]string{"CORS_ORIGINS": "https://a.example/, http://b.example:3000"}))
	if err != nil || len(c.AllowedOrigins) != 2 || c.AllowedOrigins[0] != "https://a.example" {
		t.Fatalf("%v %v", c.AllowedOrigins, err)
	}
}

func TestSameSiteNoneNeedsSecure(t *testing.T) {
	if _, err := FromGetenv(env(map[string]string{"COOKIE_SAMESITE": "none"})); err == nil {
		t.Error("SameSite=None без Secure должен быть отклонён")
	}
	if _, err := FromGetenv(env(map[string]string{"COOKIE_SAMESITE": "none", "COOKIE_SECURE": "true"})); err != nil {
		t.Error(err)
	}
}

func TestBadDuration(t *testing.T) {
	if _, err := FromGetenv(env(map[string]string{"IDLE_TIMEOUT": "abc"})); err == nil {
		t.Error("некорректная длительность должна давать ошибку")
	}
}
