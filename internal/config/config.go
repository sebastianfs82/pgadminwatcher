package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime configuration read from environment variables.
type Config struct {
	// PgAdminURL is the base URL of the pgAdmin 4 instance (no trailing slash).
	PgAdminURL string
	// PgAdminEmail is the email address used to authenticate with pgAdmin.
	PgAdminEmail string
	// PgAdminPassword is the password used to authenticate with pgAdmin.
	PgAdminPassword string
	// DefaultGroup is the name of the server group new servers are placed in
	// when the container does not carry the pgadmin.group label. Defaults to "Servers".
	DefaultGroup string
	// DeleteOnStop controls whether pgAdmin server connections are deleted when
	// their container stops or dies. When false (default), the connection entry
	// is left in pgAdmin and simply becomes unreachable until the container
	// restarts.
	DeleteOnStop bool
	// LogLevel controls verbosity: debug, info, warn, error. Defaults to info.
	LogLevel string
	// ReconcileInterval is how often a full reconciliation is run in addition to
	// event-driven reconciliation. 0 disables it. Defaults to 5 minutes.
	ReconcileInterval time.Duration
}

// Load reads configuration from environment variables and validates required fields.
func Load() (*Config, error) {
	cfg := &Config{
		PgAdminURL:        strings.TrimRight(getEnv("PGADMIN_URL", ""), "/"),
		PgAdminEmail:      getEnv("PGADMIN_EMAIL", ""),
		PgAdminPassword:   getEnv("PGADMIN_PASSWORD", ""),
		DefaultGroup:      getEnv("PGADMIN_DEFAULT_GROUP", "Servers"),
		DeleteOnStop:      getEnvBool("DELETE_ON_STOP", false),
		LogLevel:          getEnv("LOG_LEVEL", "info"),
		ReconcileInterval: getEnvDuration("RECONCILE_INTERVAL", 5*time.Minute),
	}

	if cfg.PgAdminURL == "" {
		return nil, fmt.Errorf("PGADMIN_URL environment variable is required")
	}
	if cfg.PgAdminEmail == "" {
		return nil, fmt.Errorf("PGADMIN_EMAIL environment variable is required")
	}
	if cfg.PgAdminPassword == "" {
		return nil, fmt.Errorf("PGADMIN_PASSWORD environment variable is required")
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}
