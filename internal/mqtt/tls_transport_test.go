package mqtt

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"testing"
)

func TestTransportMismatchFailsClosed(t *testing.T) {
	verified := &tls.Config{MinVersion: tls.VersionTLS13}
	for _, tc := range []struct {
		broker string
		config *tls.Config
		ok     bool
	}{
		{"tcp://127.0.0.1:1883", nil, true},
		{"ssl://127.0.0.1:8883", verified, true},
		{"tcp://127.0.0.1:8883", verified, false},
		{"ssl://127.0.0.1:8883", nil, false},
		{"mqtts://127.0.0.1:8883", verified, false},
	} {
		err := checkTransport(tc.broker, tc.config)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrTransportMismatch)) {
			t.Errorf("checkTransport(%q, TLS=%t) = %v", tc.broker, tc.config != nil, err)
		}
	}
	client := newClient(Options{Broker: "tcp://127.0.0.1:1", ClientID: "mismatch", TLSConfig: verified}, false)
	if err := client.Connect(); !errors.Is(err, ErrTransportMismatch) {
		t.Fatalf("Connect() = %v, want ErrTransportMismatch before any dial", err)
	}
	if _, err := dialTLS(&url.URL{Scheme: "tcp", Host: "127.0.0.1:1"}, verified); !errors.Is(err, ErrTransportMismatch) {
		t.Fatalf("dialTLS over tcp = %v, want a refusal", err)
	}
}

func TestDescribeConnectErrorNamesVerificationFailures(t *testing.T) {
	verification := &tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")}
	if got := DescribeConnectError(fmt.Errorf("dial: %w", verification)); got != "mqtt TLS certificate verification failed" {
		t.Fatalf("verification failure logged as %q", got)
	}
	if got := DescribeConnectError(errors.New("connection refused")); got != "mqtt TLS connection attempt failed" {
		t.Fatalf("other failure logged as %q", got)
	}
}
