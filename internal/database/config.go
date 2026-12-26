package database

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// DefaultSQLiteDSN is the default SQLite DSN (ant requires foreign_keys,
// busy_timeout and txlock=immediate).
const DefaultSQLiteDSN = "file:./forgeagent.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"

// Config selects and configures the optional relational control-plane store.
// Driver empty disables the DB backend (NATS KV compatibility mode).
type Config struct {
	Driver string `json:"driver,omitempty"` // sqlite | postgres
	DSN    string `json:"dsn,omitempty"`
	DSNEnv string `json:"dsn_env,omitempty"`

	resolvedDSN string
}

// Enabled reports whether a database driver is configured.
func (c Config) Enabled() bool { return strings.TrimSpace(c.Driver) != "" }

// Normalize validates the config and resolves DSN from env if needed.
func (c *Config) Normalize() error {
	c.Driver = strings.ToLower(strings.TrimSpace(c.Driver))
	c.DSN = strings.TrimSpace(c.DSN)
	c.DSNEnv = strings.TrimSpace(c.DSNEnv)
	if c.Driver == "" {
		return nil
	}
	if c.Driver != "sqlite" && c.Driver != "postgres" && c.Driver != "postgresql" {
		return fmt.Errorf("database.driver %q is unsupported (want sqlite or postgres)", c.Driver)
	}
	if c.Driver == "postgresql" {
		c.Driver = "postgres"
	}
	if c.DSNEnv != "" {
		v := strings.TrimSpace(os.Getenv(c.DSNEnv))
		if v == "" {
			return fmt.Errorf("database: env %s is empty", c.DSNEnv)
		}
		c.resolvedDSN = v
	} else if c.DSN != "" {
		c.resolvedDSN = c.DSN
	} else if c.Driver == "sqlite" {
		c.resolvedDSN = DefaultSQLiteDSN
	} else {
		return errors.New("database.dsn or database.dsn_env is required for postgres")
	}
	if c.Driver == "sqlite" && !strings.Contains(c.resolvedDSN, "_pragma=foreign_keys(1)") {
		// Preserve explicit user DSNs but give a clear error if ant will reject it.
		sep := "?"
		if strings.Contains(c.resolvedDSN, "?") {
			sep = "&"
		}
		c.resolvedDSN += sep + "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	}
	return nil
}

// DSNValue returns the resolved DSN. Never log it (may contain credentials).
func (c Config) DSNValue() string {
	if c.resolvedDSN != "" {
		return c.resolvedDSN
	}
	return strings.TrimSpace(c.DSN)
}
