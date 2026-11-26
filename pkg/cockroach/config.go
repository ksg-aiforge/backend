package cockroach

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

type Config struct {
	User             string        `yaml:"user"`
	Password         string        `yaml:"password"`
	UserFile         string        `yaml:"userFile"`
	PasswordFile     string        `yaml:"passwordFile"`
	Host             string        `yaml:"host"`
	Port             int           `yaml:"port"`
	Database         string        `yaml:"database"`
	SSLMode          string        `yaml:"sslMode"`
	SSLRootCert      string        `yaml:"caCert"`
	SSLCert          string        `yaml:"clientCert"`
	SSLKey           string        `yaml:"clientKey"`
	MigrationsPath   string        `yaml:"migrationsPath"`
	ConnectTimeout   time.Duration `yaml:"connectTimeout"`
	StatementTimeout time.Duration `yaml:"statementTimeout"`
	MaxOpenConns     int           `yaml:"maxOpenConns"`
	MaxIdleConns     int           `yaml:"maxIdleConns"`
	ConnMaxLifetime  time.Duration `yaml:"connMaxLifetime"`
	ConnMaxIdleTime  time.Duration `yaml:"connMaxIdleTime"`
}

func (c Config) connectionConfig() (*pgx.ConnConfig, error) {
	if c.Host == "" || c.Database == "" || (c.User == "" && c.UserFile == "") {
		return nil, errors.New("cockroach.host, cockroach.database and cockroach.user or userFile are required")
	}

	if c.Port == 0 {
		c.Port = 26257
	}

	sslMode := c.SSLMode
	if sslMode == "" {
		sslMode = "verify-full"
	}

	params := url.Values{"sslmode": {sslMode}}
	for name, value := range map[string]string{
		"sslrootcert": c.SSLRootCert,
		"sslcert":     c.SSLCert,
		"sslkey":      c.SSLKey,
	} {
		if value != "" {
			params.Set(name, value)
		}
	}

	dsn := url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(c.Port)),
		Path:     "/" + c.Database,
		RawQuery: params.Encode(),
	}

	parsed, err := pgx.ParseConfig(dsn.String())
	if err != nil {
		return nil, fmt.Errorf("decoding CockroachDB connection parameters: %w", err)
	}

	parsed.User, err = readCredential(c.User, c.UserFile, "user")
	if err != nil {
		return nil, err
	}
	parsed.Password, err = readCredential(c.Password, c.PasswordFile, "password")
	if err != nil {
		return nil, err
	}
	parsed.ConnectTimeout = positiveOr(c.ConnectTimeout, 5*time.Second)
	if c.StatementTimeout > 0 {
		parsed.RuntimeParams["statement_timeout"] = strconv.FormatInt(c.StatementTimeout.Milliseconds(), 10)
	}

	return parsed, nil
}

func readCredential(value, path, name string) (string, error) {
	if path == "" {
		return value, nil
	}

	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("reading CockroachDB %s file: %w", name, err)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("CockroachDB %s file is empty", name)
	}

	return string(data), nil
}

func positiveOr[T ~int | ~int64](value, fallback T) T {
	if value <= 0 {
		return fallback
	}

	return value
}
