// Package config loads worker configuration from an optional YAML file with
// TRAILTRANSFER_* environment overrides, applies safe defaults, and derives the
// per-worker MQTT topic names.
package config

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Config is the worker's runtime configuration. Secrets for transfer backends
// live in rclone.conf, never here.
type Config struct {
	WorkerID    string `yaml:"worker_id"`
	TopicPrefix string `yaml:"topic_prefix"`

	MQTT struct {
		Host             string `yaml:"host"`
		Port             int    `yaml:"port"`
		Username         string `yaml:"username"`
		Password         string `yaml:"password"`
		KeepAliveSeconds int    `yaml:"keep_alive_seconds"`
		TLS              struct {
			Enabled            bool   `yaml:"enabled"`
			CAFile             string `yaml:"ca_file"`
			AllowTLS12Fallback bool   `yaml:"allow_tls12_fallback"`
		} `yaml:"tls"`
	} `yaml:"mqtt"`

	PolicyFile string `yaml:"policy_file"`
	// PolicyID names the policy in evidence records (policy.id). Empty = the
	// base name of PolicyFile.
	PolicyID     string `yaml:"policy_id"`
	RcloneConfig string `yaml:"rclone_config"`
	RcloneBinary string `yaml:"rclone_binary"`

	// EvidenceJournal is the append-only journal path. Empty = in-memory chain
	// only (resets on restart); set a path on a writable/WORM volume for durable,
	// recoverable evidence.
	EvidenceJournal string `yaml:"evidence_journal"`

	// SigningKey is a PEM Ed25519 private key path. When set, every sealed record
	// is signed with it. Empty = unsigned chain.
	SigningKey string `yaml:"signing_key"`

	// DeprecatedMaxParallelJobs is read so that existing files keep loading,
	// and never used: the bound is the policy's max_parallel_jobs.
	DeprecatedMaxParallelJobs *int   `yaml:"max_parallel_jobs"`
	HealthIntervalSeconds     int    `yaml:"health_interval_seconds"`
	LogLevel                  string `yaml:"log_level"`

	// Warnings lists settings that were read and have no effect. The worker
	// logs them at start.
	Warnings []string `yaml:"-"`
}

func defaults() *Config {
	c := &Config{
		TopicPrefix:           "trailtransfer",
		RcloneBinary:          "rclone",
		HealthIntervalSeconds: 30,
		LogLevel:              "info",
	}
	c.MQTT.Port = 1883
	c.MQTT.KeepAliveSeconds = 30
	return c
}

// Load reads the optional YAML file at path (skipped if empty), overlays
// TRAILTRANSFER_* environment variables, applies defaults and validates. An
// unknown or misspelt key in the file is an error, so that a typo cannot
// leave the journal or signing switched off without notice.
func Load(path string) (*Config, error) {
	c := defaults()

	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config %q: %w", path, err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("parse config %q: %w", path, err)
		}
	}

	if err := c.applyEnv(); err != nil {
		return nil, err
	}

	const unused = "has no effect and will be removed: the limit is max_parallel_jobs in the policy file"
	if c.DeprecatedMaxParallelJobs != nil {
		c.Warnings = append(c.Warnings, "max_parallel_jobs in the worker configuration "+unused)
	}
	if os.Getenv("TRAILTRANSFER_MAX_PARALLEL_JOBS") != "" {
		c.Warnings = append(c.Warnings, "TRAILTRANSFER_MAX_PARALLEL_JOBS "+unused)
	}

	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) applyEnv() error {
	setStr(&c.WorkerID, "TRAILTRANSFER_WORKER_ID")
	setStr(&c.TopicPrefix, "TRAILTRANSFER_TOPIC_PREFIX")
	setStr(&c.MQTT.Host, "TRAILTRANSFER_MQTT_HOST")
	setInt(&c.MQTT.Port, "TRAILTRANSFER_MQTT_PORT")
	setStr(&c.MQTT.Username, "TRAILTRANSFER_MQTT_USERNAME")
	setStr(&c.MQTT.Password, "TRAILTRANSFER_MQTT_PASSWORD")
	setStr(&c.MQTT.TLS.CAFile, "TRAILTRANSFER_MQTT_TLS_CA_FILE")
	if value, ok := os.LookupEnv("TRAILTRANSFER_MQTT_TLS_ENABLED"); ok && value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("parse TRAILTRANSFER_MQTT_TLS_ENABLED: %w", err)
		}
		c.MQTT.TLS.Enabled = enabled
	}
	if value, ok := os.LookupEnv("TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK"); ok && value != "" {
		allow, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("parse TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK: %w", err)
		}
		c.MQTT.TLS.AllowTLS12Fallback = allow
	}
	setStr(&c.PolicyFile, "TRAILTRANSFER_POLICY_FILE")
	setStr(&c.PolicyID, "TRAILTRANSFER_POLICY_ID")
	setStr(&c.RcloneConfig, "TRAILTRANSFER_RCLONE_CONFIG")
	setStr(&c.RcloneBinary, "TRAILTRANSFER_RCLONE_BINARY")
	setStr(&c.EvidenceJournal, "TRAILTRANSFER_EVIDENCE_JOURNAL")
	setStr(&c.SigningKey, "TRAILTRANSFER_SIGNING_KEY")
	setInt(&c.HealthIntervalSeconds, "TRAILTRANSFER_HEALTH_INTERVAL_SECONDS")
	setStr(&c.LogLevel, "TRAILTRANSFER_LOG_LEVEL")
	return nil
}

func (c *Config) validate() error {
	if c.WorkerID == "" {
		return fmt.Errorf("worker_id is required (TRAILTRANSFER_WORKER_ID)")
	}
	if c.MQTT.Host == "" {
		return fmt.Errorf("mqtt host is required (TRAILTRANSFER_MQTT_HOST)")
	}
	if c.MQTT.Port <= 0 || c.MQTT.Port > 65535 {
		return fmt.Errorf("mqtt port %d is invalid", c.MQTT.Port)
	}
	if _, err := c.TLSConfig(); err != nil {
		return err
	}
	if c.PolicyFile == "" {
		return fmt.Errorf("policy_file is required — the policy is the security boundary (TRAILTRANSFER_POLICY_FILE)")
	}
	if c.RcloneConfig == "" {
		return fmt.Errorf("rclone_config is required (TRAILTRANSFER_RCLONE_CONFIG)")
	}
	if c.PolicyID == "" {
		c.PolicyID = filepath.Base(c.PolicyFile)
	}
	if c.HealthIntervalSeconds <= 0 {
		c.HealthIntervalSeconds = 30
	}
	return nil
}

// BrokerURL returns the configured broker address and transport scheme.
func (c *Config) BrokerURL() string {
	scheme := "tcp"
	if c.MQTT.TLS.Enabled {
		scheme = "ssl"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, c.MQTT.Host, c.MQTT.Port)
}

// TLSConfig builds the verified TLS configuration for the MQTT connection.
// A configured CA file replaces, rather than extends, the system trust roots.
func (c *Config) TLSConfig() (*tls.Config, error) {
	if !c.MQTT.TLS.Enabled {
		if c.MQTT.TLS.CAFile != "" || c.MQTT.TLS.AllowTLS12Fallback {
			return nil, errors.New("mqtt.tls.ca_file and allow_tls12_fallback require mqtt.tls.enabled")
		}
		return nil, nil
	}
	if c.MQTT.Host == "" {
		return nil, errors.New("mqtt host is required when TLS is enabled")
	}

	minVersion := uint16(tls.VersionTLS13)
	if c.MQTT.TLS.AllowTLS12Fallback {
		minVersion = tls.VersionTLS12
	}
	config := &tls.Config{
		MinVersion: minVersion,
		ServerName: c.MQTT.Host,
	}
	if c.MQTT.TLS.CAFile == "" {
		return config, nil
	}

	caPEM, err := os.ReadFile(c.MQTT.TLS.CAFile)
	if err != nil {
		return nil, fmt.Errorf("read MQTT TLS CA file %q: %w", c.MQTT.TLS.CAFile, err)
	}
	roots, err := parseCABundle(caPEM)
	if err != nil {
		return nil, fmt.Errorf("MQTT TLS CA file %q: %w", c.MQTT.TLS.CAFile, err)
	}
	config.RootCAs = roots
	return config, nil
}

// parseCABundle parses a PEM CA bundle strictly: every PEM block must be a
// certificate that parses, and at least one is required. Text between the
// blocks, such as comments in system bundles, is ignored. Unlike
// AppendCertsFromPEM, a damaged block fails instead of being skipped.
func parseCABundle(data []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	certificates := 0
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		certificates++
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("PEM block %d is %q, not a CERTIFICATE", certificates, block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("PEM block %d is not a valid certificate: %w", certificates, err)
		}
		pool.AddCert(cert)
	}
	if certificates == 0 {
		return nil, errors.New("contains no certificates")
	}
	if begins := bytes.Count(data, []byte("-----BEGIN")); begins != certificates {
		return nil, fmt.Errorf("contains %d PEM blocks but only %d could be decoded", begins, certificates)
	}
	return pool, nil
}

func (c *Config) base() string { return c.TopicPrefix + "/" + c.WorkerID }

func (c *Config) CommandTopic() string      { return c.base() + "/commands" }
func (c *Config) HealthTopic() string       { return c.base() + "/health" }
func (c *Config) CapabilitiesTopic() string { return c.base() + "/capabilities" }

func (c *Config) jobTopic(jobID, suffix string) string {
	return c.base() + "/jobs/" + jobID + "/" + suffix
}

func (c *Config) JobStatusTopic(jobID string) string   { return c.jobTopic(jobID, "status") }
func (c *Config) JobProgressTopic(jobID string) string { return c.jobTopic(jobID, "progress") }
func (c *Config) JobResultTopic(jobID string) string   { return c.jobTopic(jobID, "result") }
func (c *Config) JobLogsTopic(jobID string) string     { return c.jobTopic(jobID, "logs") }

func setStr(dst *string, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		*dst = v
	}
}

func setInt(dst *int, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}
