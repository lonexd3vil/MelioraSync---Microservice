// Package config reads and validates Meliora Sync's environment.
//
// Sync is the riskiest split in the plan — it moves the write-heavy tables off
// the authority — so its configuration is explicit: a missing database id or
// bucket stops the process at boot instead of failing a user's upload halfway.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Backends.
const (
	IndexD1     = "d1"
	IndexMemory = "memory"
	BodiesR2    = "r2"
	BodiesMem   = "memory"
)

// Config is the whole environment contract.
type Config struct {
	Env      string
	Host     string
	Port     string
	LogLevel string

	// Secrets[0] verifies sync tokens; the rest are accepted during a
	// rotation. The authority mints with Secrets[0]'s counterpart.
	Secrets []string

	// TokenSkew tolerates clock drift between the authority and this service.
	TokenSkew time.Duration

	IndexBackend string

	// Cloudflare API access for D1. The token needs "D1: Edit" on the account
	// (or on the database) and nothing else.
	AccountID    string
	APIToken     string
	D1DatabaseID string

	BodiesBackend string

	// R2 is the S3-compatible API. Endpoint defaults to
	// https://<account>.r2.cloudflarestorage.com when left empty.
	R2Endpoint  string
	R2Bucket    string
	R2AccessKey string
	R2SecretKey string
	R2Region    string

	// MaxBodyBytes bounds one message body. A chat turn is text; attachments
	// are not stored here.
	MaxBodyBytes int64

	// Page sizes for the list routes.
	PageDefault int
	PageMax     int

	// MaxTitleBytes bounds a conversation title.
	MaxTitleBytes int
}

// Load reads and validates the environment.
func Load() (Config, error) {
	cfg := Config{
		Env:           env("ENV", "development"),
		Host:          env("HOST", "0.0.0.0"),
		Port:          env("PORT", "8080"),
		LogLevel:      strings.ToLower(env("LOG_LEVEL", "info")),
		TokenSkew:     envDuration("SYNC_TOKEN_SKEW", 2*time.Minute),
		IndexBackend:  strings.ToLower(env("SYNC_INDEX_BACKEND", IndexD1)),
		AccountID:     env("CLOUDFLARE_ACCOUNT_ID", ""),
		APIToken:      env("CLOUDFLARE_API_TOKEN", ""),
		D1DatabaseID:  env("D1_DATABASE_ID", ""),
		BodiesBackend: strings.ToLower(env("SYNC_BODIES_BACKEND", BodiesR2)),
		R2Endpoint:    strings.TrimRight(env("R2_ENDPOINT", ""), "/"),
		R2Bucket:      env("R2_BUCKET", ""),
		R2AccessKey:   env("R2_ACCESS_KEY_ID", ""),
		R2SecretKey:   env("R2_SECRET_ACCESS_KEY", ""),
		R2Region:      env("R2_REGION", "auto"),
		MaxBodyBytes:  envInt64("SYNC_MAX_BODY_BYTES", 1<<20),
		PageDefault:   int(envInt64("SYNC_PAGE_SIZE", 50)),
		PageMax:       int(envInt64("SYNC_PAGE_SIZE_MAX", 200)),
		MaxTitleBytes: int(envInt64("SYNC_MAX_TITLE_BYTES", 200)),
	}

	for _, name := range []string{"SYNC_TOKEN_SECRET", "SYNC_TOKEN_SECRET_PREVIOUS"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			cfg.Secrets = append(cfg.Secrets, value)
		}
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) validate() error {
	if len(c.Secrets) == 0 && c.Env != "development" {
		return fmt.Errorf("SYNC_TOKEN_SECRET is required outside development")
	}

	switch c.IndexBackend {
	case IndexD1:
		if c.AccountID == "" || c.APIToken == "" || c.D1DatabaseID == "" {
			return fmt.Errorf("CLOUDFLARE_ACCOUNT_ID, CLOUDFLARE_API_TOKEN and D1_DATABASE_ID are required when SYNC_INDEX_BACKEND=%s", c.IndexBackend)
		}
	case IndexMemory:
	default:
		return fmt.Errorf("SYNC_INDEX_BACKEND must be %q or %q", IndexD1, IndexMemory)
	}

	switch c.BodiesBackend {
	case BodiesR2:
		if c.R2Bucket == "" || c.R2AccessKey == "" || c.R2SecretKey == "" {
			return fmt.Errorf("R2_BUCKET, R2_ACCESS_KEY_ID and R2_SECRET_ACCESS_KEY are required when SYNC_BODIES_BACKEND=%s", c.BodiesBackend)
		}
		if c.AccountID == "" && c.R2Endpoint == "" {
			return fmt.Errorf("R2_ENDPOINT is required when CLOUDFLARE_ACCOUNT_ID is empty")
		}
		if endpoint := c.R2URL(); endpoint != "" {
			parsed, err := url.Parse(endpoint)
			if err != nil || parsed.Scheme != "https" {
				return fmt.Errorf("R2_ENDPOINT must be an https:// S3 endpoint")
			}
		}
	case BodiesMem:
	default:
		return fmt.Errorf("SYNC_BODIES_BACKEND must be %q or %q", BodiesR2, BodiesMem)
	}

	if c.MaxBodyBytes < 1024 {
		return fmt.Errorf("SYNC_MAX_BODY_BYTES must be at least 1024")
	}
	if c.PageDefault < 1 || c.PageMax < c.PageDefault {
		return fmt.Errorf("SYNC_PAGE_SIZE must be positive and at most SYNC_PAGE_SIZE_MAX")
	}
	if c.MaxTitleBytes < 16 {
		return fmt.Errorf("SYNC_MAX_TITLE_BYTES must be at least 16")
	}
	if c.TokenSkew < 0 {
		return fmt.Errorf("SYNC_TOKEN_SKEW cannot be negative")
	}
	return nil
}

// Addr is the listen address.
func (c Config) Addr() string { return c.Host + ":" + c.Port }

// R2URL is the S3 endpoint in use.
func (c Config) R2URL() string {
	if c.R2Endpoint != "" {
		return c.R2Endpoint
	}
	if c.AccountID == "" {
		return ""
	}
	return "https://" + c.AccountID + ".r2.cloudflarestorage.com"
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func envInt64(name string, fallback int64) int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func envDuration(name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return parsed
}
