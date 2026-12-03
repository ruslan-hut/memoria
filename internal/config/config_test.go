package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRulesFiles(t *testing.T) {
	tests := []struct {
		path  string
		types []string
	}{
		{"testdata/obfuscation.yaml", []string{"Документ.Накладная", "Документ.КассовыйОрдер", "Справочник.Контрагенты"}},
		{"../../config/obfuscation.example.yaml", []string{"Документ.Накладная", "Документ.КассовыйОрдер", "Справочник.Контрагенты"}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rules, err := LoadRules(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			for _, objectType := range tt.types {
				if _, ok := rules.Mask[objectType]; !ok {
					t.Errorf("no rule for %s", objectType)
				}
				if len(rules.Titles[objectType]) == 0 {
					t.Errorf("no title rule for %s", objectType)
				}
			}
			if slices.Contains(rules.Mask["Справочник.Контрагенты"].Header, "Наименование") {
				t.Error("Справочник.Контрагенты: Наименование must not be masked")
			}
		})
	}
}

func TestLoadRulesRejects(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{"type without class", "rules:\n  Накладная:\n    header: [Получатель]\n", "Накладная"},
		{"empty rule", "rules:\n  Документ.Накладная: {}\n", "no header or tables"},
		{"not yaml", "rules: [", "obfuscation rules"},
		{"title type without class", "titles:\n  Накладная: [Номер]\n", "titles"},
		{"empty title rule", "titles:\n  Документ.Накладная: []\n", "no attributes"},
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
