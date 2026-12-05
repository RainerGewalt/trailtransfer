package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearTLSEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ENABLED", "")
	t.Setenv("TRAILTRANSFER_MQTT_TLS_CA_FILE", "")
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK", "")
}

func tlsConfigFile(t *testing.T, tlsFields string) string {
	t.Helper()
	body := strings.Replace(minimal, "  host: localhost\n", "  host: localhost\n  tls:\n"+tlsFields, 1)
	return writeConfig(t, body)
}

func testCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "TrailTransfer test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestTLSDisabledKeepsTCPDefaults(t *testing.T) {
	clearTLSEnvironment(t)
	cfg, err := Load(writeConfig(t, minimal))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.BrokerURL(); got != "tcp://localhost:1883" {
		t.Fatalf("BrokerURL() = %q, want existing TCP default", got)
	}
	if tlsConfig, err := cfg.TLSConfig(); err != nil || tlsConfig != nil {
		t.Fatalf("disabled TLS config = %v, %v; want nil, nil", tlsConfig, err)
	}
}

func TestTLSUsesTLS13AndConfiguredHost(t *testing.T) {
	clearTLSEnvironment(t)
	cfg, err := Load(tlsConfigFile(t, "    enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig, err := cfg.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BrokerURL() != "ssl://localhost:1883" {
		t.Fatalf("TLS must preserve the configured port: %q", cfg.BrokerURL())
	}
	if tlsConfig.MinVersion != tls.VersionTLS13 || tlsConfig.ServerName != "localhost" || tlsConfig.InsecureSkipVerify {
		t.Fatalf("unexpected secure TLS defaults: %+v", tlsConfig)
	}
	if tlsConfig.RootCAs != nil {
		t.Fatal("system trust roots must be used when ca_file is omitted")
	}
}

func TestTLSAllowsTLS12OnlyWhenExplicit(t *testing.T) {
	clearTLSEnvironment(t)
	cfg, err := Load(tlsConfigFile(t, "    enabled: true\n    allow_tls12_fallback: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig, err := cfg.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("explicit TLS 1.2 fallback has minimum %x, want TLS 1.2", tlsConfig.MinVersion)
	}
}

func TestTLSUsesOnlyConfiguredCAFile(t *testing.T) {
	clearTLSEnvironment(t)
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPath, testCAPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "    enabled: true\n    ca_file: " + caPath + "\n"
	cfg, err := Load(tlsConfigFile(t, body))
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig, err := cfg.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig.RootCAs == nil {
		t.Fatal("configured CA bundle must replace system roots with an explicit pool")
	}
}

func TestTLSRejectsInvalidSettings(t *testing.T) {
	cases := []struct {
		name   string
		fields string
	}{
		{name: "CA file while disabled", fields: "    ca_file: /missing/ca.pem\n"},
		{name: "TLS 1.2 fallback while disabled", fields: "    allow_tls12_fallback: true\n"},
		{name: "missing CA file", fields: "    enabled: true\n    ca_file: /missing/ca.pem\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearTLSEnvironment(t)
			if _, err := Load(tlsConfigFile(t, tc.fields)); err == nil {
				t.Fatal("invalid TLS settings unexpectedly loaded")
			}
		})
	}

	clearTLSEnvironment(t)
	invalidCA := filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(invalidCA, []byte("not a PEM certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(tlsConfigFile(t, "    enabled: true\n    ca_file: "+invalidCA+"\n")); err == nil {
		t.Fatal("invalid CA bundle unexpectedly loaded")
	}
}

func TestTLSEnvironmentOverridesAndRejectsInvalidBooleans(t *testing.T) {
	clearTLSEnvironment(t)
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ENABLED", "true")
	cfg, err := Load(writeConfig(t, minimal))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.MQTT.TLS.Enabled || cfg.BrokerURL() != "ssl://localhost:1883" {
		t.Fatalf("TLS environment override not applied: %+v", cfg.MQTT.TLS)
	}

	t.Setenv("TRAILTRANSFER_MQTT_TLS_ENABLED", "sometimes")
	if _, err := Load(writeConfig(t, minimal)); err == nil || !strings.Contains(err.Error(), "TRAILTRANSFER_MQTT_TLS_ENABLED") {
		t.Fatalf("invalid TLS boolean must return a named error, got %v", err)
	}
}

func writeTLSTestFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTLSConfiguredCABundleIsTheWholeTrustSet(t *testing.T) {
	clearTLSEnvironment(t)
	first, second := testCAPEM(t), testCAPEM(t)
	bundle := "# synthetic bundle\n" + string(first) + "\n# second CA\n" + string(second)
	cfg, err := Load(tlsConfigFile(t, "    enabled: true\n    ca_file: "+writeTLSTestFile(t, []byte(bundle))+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig, err := cfg.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := x509.NewCertPool()
	want.AppendCertsFromPEM(append(append([]byte(nil), first...), second...))
	if !tlsConfig.RootCAs.Equal(want) {
		t.Fatal("RootCAs must hold exactly the configured CAs, without system roots")
	}
}

func TestTLSRejectsEmptyAndPartlyMalformedCABundles(t *testing.T) {
	valid := string(testCAPEM(t))
	badDER := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")}))
	key := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("synthetic")}))
	corrupted := "-----BEGIN CERTIFICATE-----\n!!not base64!!\n-----END CERTIFICATE-----\n"
	for _, tc := range [][2]string{
		{"empty", ""},
		{"whitespace only", "\n \n"},
		{"corrupted block before a valid one", corrupted + valid},
		{"corrupted block after a valid one", valid + corrupted},
		{"block that is not DER", valid + badDER},
		{"private key block", valid + key},
		{"truncated last block", valid + valid[:len(valid)/2]},
	} {
		t.Run(tc[0], func(t *testing.T) {
			clearTLSEnvironment(t)
			caPath := writeTLSTestFile(t, []byte(tc[1]))
			_, err := Load(tlsConfigFile(t, "    enabled: true\n    ca_file: "+caPath+"\n"))
			if err == nil || !strings.Contains(err.Error(), caPath) {
				t.Fatalf("Load() error = %v, want one that names %s", err, caPath)
			}
		})
	}
}

func TestTLSEnvironmentOverridesYAMLIncludingFalse(t *testing.T) {
	clearTLSEnvironment(t)
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ENABLED", "false")
	cfg, err := Load(tlsConfigFile(t, "    enabled: true\n"))
	if err != nil || cfg.BrokerURL() != "tcp://localhost:1883" {
		t.Fatalf("explicit false must override YAML enabled: %v", err)
	}

	clearTLSEnvironment(t)
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK", "false")
	cfg, err = Load(tlsConfigFile(t, "    enabled: true\n    allow_tls12_fallback: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig, err := cfg.TLSConfig(); err != nil || tlsConfig == nil || tlsConfig.MinVersion != tls.VersionTLS13 {
		t.Fatalf("explicit false must restore the TLS 1.3 minimum: %v", err)
	}

	clearTLSEnvironment(t)
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ENABLED", "true")
	t.Setenv("TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK", "true")
	t.Setenv("TRAILTRANSFER_MQTT_TLS_CA_FILE", writeTLSTestFile(t, testCAPEM(t)))
	cfg, err = Load(writeConfig(t, minimal))
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig, err := cfg.TLSConfig(); err != nil || tlsConfig == nil || tlsConfig.MinVersion != tls.VersionTLS12 || tlsConfig.RootCAs == nil {
		t.Fatalf("environment-only TLS settings not applied: %v", err)
	}

	t.Setenv("TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK", "sometimes")
	if _, err := Load(writeConfig(t, minimal)); err == nil || !strings.Contains(err.Error(), "TRAILTRANSFER_MQTT_TLS_ALLOW_TLS12_FALLBACK") {
		t.Fatalf("invalid boolean must return a named error, got %v", err)
	}
}
