package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/ilyakaznacheev/cleanenv"
	"gopkg.in/yaml.v3"

	"github.com/ruslan/memoria/internal/domain"
)

type Config struct {
	App         AppConfig         `yaml:"app"`
	HTTP        HTTPConfig        `yaml:"http"`
	MongoDB     MongoDBConfig     `yaml:"mongodb"`
	Auth        AuthConfig        `yaml:"auth"`
	Versions    VersionsConfig    `yaml:"versions"`
	Obfuscation ObfuscationConfig `yaml:"obfuscation"`
	Log         LogConfig         `yaml:"log"`
}

type AppConfig struct {
	Name        string `yaml:"name" env:"APP_NAME" env-default:"memoria"`
	Environment string `yaml:"environment" env:"APP_ENV" env-default:"development"`
}

type HTTPConfig struct {
	Host            string        `yaml:"host" env:"HTTP_HOST" env-default:"0.0.0.0"`
	Port            int           `yaml:"port" env:"HTTP_PORT" env-default:"8080"`
	ReadTimeout     time.Duration `yaml:"read_timeout" env:"HTTP_READ_TIMEOUT" env-default:"60s"`
	WriteTimeout    time.Duration `yaml:"write_timeout" env:"HTTP_WRITE_TIMEOUT" env-default:"60s"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout" env:"HTTP_SHUTDOWN_TIMEOUT" env-default:"10s"`
	// MaxBodyBytes caps one ingest request. A single snapshot of the largest
	// 1C invoice is ~0.6 MB, so the default leaves room for a full batch.
	MaxBodyBytes int64 `yaml:"max_body_bytes" env:"HTTP_MAX_BODY_BYTES" env-default:"67108864"`
}

type MongoDBConfig struct {
	URI                    string        `yaml:"uri" env:"MONGODB_URI" env-default:"mongodb://localhost:27017"`
	Database               string        `yaml:"database" env:"MONGODB_DATABASE" env-default:"memoria"`
	ConnectTimeout         time.Duration `yaml:"connect_timeout" env:"MONGODB_CONNECT_TIMEOUT" env-default:"10s"`
	ServerSelectionTimeout time.Duration `yaml:"server_selection_timeout" env:"MONGODB_SERVER_SELECTION_TIMEOUT" env-default:"30s"`
}

// AuthConfig holds static API keys. Keys are split by purpose rather than
// carrying per-key scopes: the obfuscation key must never be the one the
// exchange driver sends on every run.
type AuthConfig struct {
	// APIKeys grant versions:write and versions:read (1C exchange driver and the
	// version history form).
	APIKeys []string `yaml:"api_keys" env:"API_KEYS" env-separator:","`
	// ObfuscateKeys grant subjects:obfuscate only.
	ObfuscateKeys []string `yaml:"obfuscate_keys" env:"OBFUSCATE_KEYS" env-separator:","`
}

type VersionsConfig struct {
	// RetentionDays is the TTL of a version counted from written_at. Applied to
	// the TTL index on every startup, so changing it needs only a restart.
	RetentionDays int `yaml:"retention_days" env:"VERSIONS_RETENTION_DAYS" env-default:"180"`
	// MaxBatch caps the number of versions in one ingest request.
	MaxBatch int `yaml:"max_batch" env:"VERSIONS_MAX_BATCH" env-default:"500"`
}

// ObfuscationConfig points to the rules file: mask rules and title rules.
// Rules name attributes of a particular 1C configuration, so they live outside
// the repository: the image expects the file mounted at the default path, and
// the repository ships only config/obfuscation.example.yaml.
type ObfuscationConfig struct {
	// Mask replaces strings and reference presentations.
	Mask string `yaml:"mask" env:"OBFUSCATION_MASK" env-default:"***"`
	// RulesFile is the YAML file with rules by object_type.
	RulesFile string `yaml:"rules_file" env:"OBFUSCATION_RULES_FILE" env-default:"/etc/memoria/obfuscation.yaml"`
	// Rules are the mask rules loaded from RulesFile.
	Rules map[string]domain.MaskRule `yaml:"-"`
	// Titles are the title attributes loaded from RulesFile.
	Titles map[string][]string `yaml:"-"`
}

// Rules is the content of the rules file.
type Rules struct {
	// Mask lists attributes with personal data by object_type.
	Mask map[string]domain.MaskRule `yaml:"rules"`
	// Titles lists header attributes that make up the title by object_type.
	Titles map[string][]string `yaml:"titles"`
}

// LoadRules reads the rules file. The file is required: without it
// obfuscation would register subjects and silently mask nothing. Title rules
// are optional: a type without one stores versions without a title.
func LoadRules(path string) (*Rules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("obfuscation rules (obfuscation.rules_file / OBFUSCATION_RULES_FILE): %w", err)
	}
	var f Rules
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("obfuscation rules %s: %w", path, err)
	}
	for objectType, rule := range f.Mask {
		if _, err := domain.ObjectClass(objectType); err != nil {
			return nil, fmt.Errorf("obfuscation rules %s: %w", path, err)
		}
		if len(rule.Header) == 0 && len(rule.Tables) == 0 {
			return nil, fmt.Errorf("obfuscation rules %s: %s has no header or tables", path, objectType)
		}
	}
	for objectType, attrs := range f.Titles {
		if _, err := domain.ObjectClass(objectType); err != nil {
			return nil, fmt.Errorf("obfuscation rules %s: titles: %w", path, err)
		}
		if len(attrs) == 0 {
			return nil, fmt.Errorf("obfuscation rules %s: titles: %s has no attributes", path, objectType)
		}
	}
	return &f, nil
}

type LogConfig struct {
	Level  string `yaml:"level" env:"LOG_LEVEL" env-default:"info"`
	Format string `yaml:"format" env:"LOG_FORMAT" env-default:"text"`
}

// Load reads the YAML file when it exists and applies env overrides on top.
// A missing file is not an error: containers are configured by env alone.
func Load(path string) (*Config, error) {
	var cfg Config

	if _, err := os.Stat(path); err == nil {
		if err := cleanenv.ReadConfig(path, &cfg); err != nil {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
	} else if err := cleanenv.ReadEnv(&cfg); err != nil {
		return nil, fmt.Errorf("read env: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	rules, err := LoadRules(cfg.Obfuscation.RulesFile)
	if err != nil {
		return nil, err
	}
	cfg.Obfuscation.Rules, cfg.Obfuscation.Titles = rules.Mask, rules.Titles

	return &cfg, nil
}

func (c *Config) Validate() error {
	if len(nonEmpty(c.Auth.APIKeys)) == 0 {
		return errors.New("auth.api_keys (API_KEYS) is empty: the service would reject every request")
	}
	if c.Versions.RetentionDays <= 0 {
		return fmt.Errorf("versions.retention_days must be positive, got %d", c.Versions.RetentionDays)
	}
	if c.Versions.MaxBatch <= 0 {
		return fmt.Errorf("versions.max_batch must be positive, got %d", c.Versions.MaxBatch)
	}
	if c.Obfuscation.Mask == "" {
		return errors.New("obfuscation.mask is empty")
	}
	for _, k := range nonEmpty(c.Auth.ObfuscateKeys) {
		if slices.Contains(c.Auth.APIKeys, k) {
			return errors.New("auth: an obfuscate key is also an api key; the exchange driver key must not grant subjects:obfuscate")
		}
	}
	return nil
}

func (v VersionsConfig) Retention() time.Duration {
	return time.Duration(v.RetentionDays) * 24 * time.Hour
}

func nonEmpty(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
