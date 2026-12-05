package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

func main() {
	outputDir := flag.String("out", "", "directory for generated test certificates")
	flag.Parse()
	if *outputDir == "" {
		fmt.Fprintln(os.Stderr, "usage: mqtt-tls-test-certs --out <directory>")
		os.Exit(2)
	}
	if err := generate(*outputDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(outputDir string) error {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return fmt.Errorf("create certificate directory: %w", err)
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate CA key: %w", err)
	}
	now := time.Now().UTC()
	caSerial, err := serialNumber()
	if err != nil {
		return err
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "TrailTransfer TLS integration CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("create CA certificate: %w", err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return fmt.Errorf("parse CA certificate: %w", err)
	}
	if err := writePEM(filepath.Join(outputDir, "ca.crt"), "CERTIFICATE", caDER, 0o644); err != nil {
		return err
	}

	unknownCAKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate unknown CA key: %w", err)
	}
	unknownCATemplate := *caTemplate
	unknownCASerial, err := serialNumber()
	if err != nil {
		return err
	}
	unknownCATemplate.SerialNumber = unknownCASerial
	unknownCATemplate.Subject = pkix.Name{CommonName: "Untrusted TrailTransfer test CA"}
	unknownCADER, err := x509.CreateCertificate(rand.Reader, &unknownCATemplate, &unknownCATemplate, &unknownCAKey.PublicKey, unknownCAKey)
	if err != nil {
		return fmt.Errorf("create unknown CA certificate: %w", err)
	}
	if err := writePEM(filepath.Join(outputDir, "unknown-ca.crt"), "CERTIFICATE", unknownCADER, 0o644); err != nil {
		return err
	}

	names, addresses := []string{"localhost", "mqtt"}, []net.IP{net.ParseIP("127.0.0.1")}
	if err := writeServerCertificate(outputDir, "server", ca, caKey, names, addresses, now.Add(-time.Hour), now.Add(12*time.Hour)); err != nil {
		return err
	}
	if err := writeServerCertificate(outputDir, "expired", ca, caKey, names, addresses, now.Add(-48*time.Hour), now.Add(-24*time.Hour)); err != nil {
		return err
	}
	// A valid chain for a name the tests never use as mqtt.host.
	if err := writeServerCertificate(outputDir, "wronghost", ca, caKey, []string{"wrong-host.invalid"}, nil, now.Add(-time.Hour), now.Add(12*time.Hour)); err != nil {
		return err
	}
	return nil
}

func writeServerCertificate(outputDir, name string, ca *x509.Certificate, caKey *ecdsa.PrivateKey, dnsNames []string, ips []net.IP, notBefore, notAfter time.Time) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate %s server key: %w", name, err)
	}
	serial, err := serialNumber()
	if err != nil {
		return err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     dnsNames,
		IPAddresses:  ips,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("create %s server certificate: %w", name, err)
	}
	if err := writePEM(filepath.Join(outputDir, name+".crt"), "CERTIFICATE", der, 0o644); err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal %s server key: %w", name, err)
	}
	if err := writePEM(filepath.Join(outputDir, name+".key"), "PRIVATE KEY", keyDER, 0o600); err != nil {
		return err
	}
	return nil
}

func serialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return serial, nil
}

func writePEM(path, blockType string, der []byte, mode os.FileMode) error {
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}
