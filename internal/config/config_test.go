package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShippedRules(t *testing.T) {
	rules, err := LoadRules("../../config/obfuscation.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, objectType := range []string{"Документ.РасходнаяНакладная", "Документ.КассовыйОрдер", "Справочник.Контрагенты"} {
		if _, ok := rules[objectType]; !ok {
			t.Errorf("no rule for %s", objectType)
		}
	}
	if _, ok := rules["Справочник.Товары"]; ok {
		t.Error("Справочник.Товары holds no personal data and must have no rule")
	}
}

func TestLoadRulesRejects(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{"type without class", "rules:\n  РасходнаяНакладная:\n    header: [Получил]\n", "РасходнаяНакладная"},
		{"empty rule", "rules:\n  Документ.РасходнаяНакладная: {}\n", "no header or tables"},
		{"not yaml", "rules: [", "obfuscation rules"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rules.yaml")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadRules(path)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("got %v, want %q", err, tt.wantErr)
			}
		})
	}
	if _, err := LoadRules(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("missing file must fail")
	}
}

func TestValidate(t *testing.T) {
	valid := func() Config {
		return Config{
			Auth:        AuthConfig{APIKeys: []string{"a"}, ObfuscateKeys: []string{"o"}},
			Versions:    VersionsConfig{RetentionDays: 180, MaxBatch: 500},
			Obfuscation: ObfuscationConfig{Mask: "***"},
		}
	}
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{"valid", func(*Config) {}, ""},
		{"no api keys", func(c *Config) { c.Auth.APIKeys = []string{""} }, "api_keys"},
		{"shared key", func(c *Config) { c.Auth.ObfuscateKeys = []string{"a"} }, "obfuscate key is also an api key"},
		{"retention", func(c *Config) { c.Versions.RetentionDays = 0 }, "retention_days"},
		{"empty mask", func(c *Config) { c.Obfuscation.Mask = "" }, "mask"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(&c)
			err := c.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("got %v, want %q", err, tt.wantErr)
			}
		})
	}
}
