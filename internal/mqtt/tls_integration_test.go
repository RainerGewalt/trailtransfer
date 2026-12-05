package mqtt

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestTLSBrokerIntegration runs twice against the stack of
// scripts/mqtt-tls-integration.sh: phase "initial", then phase "restarted"
// after a Mosquitto restart. Every client is built from config.Load,
// BrokerURL and TLSConfig (wiringClient); no test sets a server name.
func TestTLSBrokerIntegration(t *testing.T) {
	phase := requiredIntegrationEnv(t, "TRAILTRANSFER_MQTT_TLS_TEST_PHASE")
	tlsPort := integrationPort(t, "TRAILTRANSFER_MQTT_TLS_TEST_PORT")
	caFile := requiredIntegrationEnv(t, "TRAILTRANSFER_MQTT_TLS_TEST_CA_FILE")
	outputDir := requiredIntegrationEnv(t, "TRAILTRANSFER_MQTT_TLS_TEST_OUTPUT_DIR")
	jobID, outputFile, want := "tls-job-001", "payload.txt", "TLS integration payload\n"
	if phase == "restarted" {
		jobID, outputFile, want = "tls-job-002", "payload-2.txt", "TLS reconnect payload\n"
	}

	// Readiness first: the trusted CA with mqtt.host as an IP address (IP SAN).
	client := integrationConnect(t, wiringTLS("127.0.0.1", tlsPort, caFile))
	if phase == "restarted" {
		requireNoMarker(t, client)
	}
	// The broker keeps nothing across a restart (persistence false), so
	// retained capabilities in phase "restarted" were published by the worker
	// after it reconnected over TLS and subscribed to its command topic again.
	waitForWorker(t, client)
	runIntegrationJob(t, client, jobID, filepath.Join(outputDir, outputFile), want)
	if phase != "initial" {
		return
	}
	if err := client.Publish(integrationMarker, 1, true, []byte("initial")); err != nil {
		t.Fatalf("publish the restart marker: %v", err)
	}
	runBrokerNegatives(t, tlsPort, caFile)
}

const integrationMarker = "trailtransfer-tls-test/restart-marker"

// integrationConnect connects once through the production configuration.
func integrationConnect(t *testing.T, s wiringSettings) *Client {
	t.Helper()
	client, _ := wiringClient(t, s, false)
	if err := client.Connect(); err != nil {
		t.Fatalf("connect to %s:%d: %v", s.host, s.port, err)
	}
	return client
}

// requireNoMarker proves the restart: Mosquitto delivers a subscription's
// retained messages before handling the client's next publish, so a
// surviving marker would arrive before the probe.
func requireNoMarker(t *testing.T, client *Client) {
	t.Helper()
	topics := make(chan string, 4)
	probe := integrationMarker + "/probe"
	for _, topic := range []string{integrationMarker, probe} {
		if err := client.Subscribe(topic, 1, func(got string, _ []byte) { topics <- got }); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Publish(probe, 1, false, []byte("probe")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-topics:
		if got != probe {
			t.Fatal("the retained marker survived: the broker was not restarted")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("probe not delivered (hang guard)")
	}
}

func waitForWorker(t *testing.T, client *Client) {
	t.Helper()
	capabilities := make(chan []byte, 1)
	if err := client.Subscribe("trailtransfer/tls-test/capabilities", 1, func(_ string, payload []byte) {
		select {
		case capabilities <- append([]byte(nil), payload...):
		default:
		}
	}); err != nil {
		t.Fatalf("subscribe to retained capabilities: %v", err)
	}
	select {
	case payload := <-capabilities:
		var event struct {
			EventType string `json:"event_type"`
			WorkerID  string `json:"worker_id"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode worker capabilities: %v", err)
		}
		if event.EventType != "capabilities" || event.WorkerID != "tls-test" {
			t.Fatalf("unexpected worker capabilities: %+v", event)
		}
	case <-time.After(150 * time.Second):
		t.Fatal("worker did not publish retained capabilities over TLS (hang guard)")
	}
}

func runIntegrationJob(t *testing.T, client *Client, jobID, outputFile, want string) {
	t.Helper()
	result := make(chan []byte, 1)
	resultTopic := "trailtransfer/tls-test/jobs/" + jobID + "/result"
	if err := client.Subscribe(resultTopic, 1, func(_ string, payload []byte) {
		select {
		case result <- append([]byte(nil), payload...):
		default:
		}
	}); err != nil {
		t.Fatalf("subscribe to job result: %v", err)
	}
	command, err := json.Marshal(map[string]any{
		"job_id":    jobID,
		"action":    "copy",
		"source":    "/data/input",
		"target":    "/data/output",
		"recursive": true,
		"dry_run":   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Publish("trailtransfer/tls-test/commands", 1, false, command); err != nil {
		t.Fatalf("publish transfer command over TLS: %v", err)
	}
	select {
	case payload := <-result:
		var event struct {
			EventType string `json:"event_type"`
			Payload   struct {
				Status string `json:"status"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode job result: %v", err)
		}
		if event.EventType != "transfer.job.result" || event.Payload.Status != "completed" {
			t.Fatalf("TLS job result = %+v, want completed: %s", event, payload)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("timed out waiting for the TLS job result (hang guard)")
	}
	if contents, err := os.ReadFile(outputFile); err != nil {
		t.Fatalf("read copied output: %v", err)
	} else if string(contents) != want {
		t.Fatalf("copied output = %q", contents)
	}
}

// runBrokerNegatives runs after the trusted connection above has shown that
// the broker is up; each failure must carry its expected cause.
func runBrokerNegatives(t *testing.T, tlsPort int, caFile string) {
	ip := "127.0.0.1"
	t.Run("DNS SAN", func(t *testing.T) {
		integrationConnect(t, wiringTLS("localhost", tlsPort, caFile))
	})
	t.Run("unknown CA", func(t *testing.T) {
		s := wiringTLS(ip, tlsPort, requiredIntegrationEnv(t, "TRAILTRANSFER_MQTT_TLS_TEST_UNKNOWN_CA_FILE"))
		expectVerificationFailure(t, s, isUnknownAuthority)
	})
	t.Run("wrong host", func(t *testing.T) {
		// Valid chain; the certificate names only wrong-host.invalid.
		s := wiringTLS(ip, integrationPort(t, "TRAILTRANSFER_MQTT_TLS_TEST_WRONG_HOST_PORT"), caFile)
		expectVerificationFailure(t, s, isHostnameError)
	})
	t.Run("expired certificate", func(t *testing.T) {
		s := wiringTLS(ip, integrationPort(t, "TRAILTRANSFER_MQTT_TLS_TEST_EXPIRED_PORT"), caFile)
		expectVerificationFailure(t, s, isExpired)
	})
	t.Run("plaintext TCP client against the TLS-only listener", func(t *testing.T) {
		client, rec := wiringClient(t, wiringSettings{host: ip, port: tlsPort}, false)
		err := client.Connect()
		errs, _ := rec.failures()
		if err == nil || strings.Contains(err.Error(), "refused") || len(errs) != 0 {
			t.Fatalf("Connect() = %v, TLS failures %v; want a refusal by the live TLS listener", err, errs)
		}
		if err := client.Publish("trailtransfer/tls-test/commands", 1, false, []byte("{}")); !errors.Is(err, ErrNotConnected) {
			t.Fatalf("a command could be sent without TLS: %v", err)
		}
	})
	t.Run("password authentication", func(t *testing.T) {
		s := wiringTLS(ip, integrationPort(t, "TRAILTRANSFER_MQTT_TLS_TEST_AUTH_PORT"), caFile)
		s.user = requiredIntegrationEnv(t, "TRAILTRANSFER_MQTT_TLS_TEST_USERNAME")
		s.password = requiredIntegrationEnv(t, "TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD")
		integrationConnect(t, s)
		password := s.password
		s.password += "-wrong"
		client, rec := wiringClient(t, s, false)
		err := client.Connect()
		errs, logged := rec.failures()
		if !isAuthRefusal(err) || len(errs) != 0 {
			t.Fatal("a wrong password must be refused with an MQTT authentication refusal after a completed TLS handshake")
		}
		if strings.Contains(err.Error()+logged, password) {
			t.Fatal("the password appears in the Connect error or the OnConnectError log line")
		}
	})
	t.Run("TLS client against the plaintext-only listener", func(t *testing.T) {
		plainPort := integrationPort(t, "TRAILTRANSFER_MQTT_TLS_TEST_PLAIN_PORT")
		// Readiness: a plaintext client connects to the same listener first.
		integrationConnect(t, wiringSettings{host: ip, port: plainPort})
		client, rec := wiringClient(t, wiringTLS(ip, plainPort, caFile), false)
		err := client.Connect()
		errs, logged := rec.failures()
		var verification *tls.CertificateVerificationError
		if err == nil || client.IsConnected() || len(errs) != 1 || errors.As(errs[0], &verification) {
			t.Fatalf("Connect() = %v, TLS failures %v; want one failed TLS connection and no session", err, errs)
		}
		if !strings.Contains(logged, "mqtt TLS connection attempt failed") {
			t.Fatalf("the failed TLS connection was not logged: %q", logged)
		}
	})
	t.Run("TLS 1.2-only listener (test-only Mosquitto 2 service)", func(t *testing.T) {
		// A test-only Mosquitto 2 listener: tls_version tlsv1.2 sets only its
		// minimum; an isolated OpenSSL config on that service sets the maximum
		// to TLS 1.2. Test-only, not a deployment recommendation.
		port := integrationPort(t, "TRAILTRANSFER_MQTT_TLS_TEST_TLS12_PORT")
		s := wiringTLS(ip, port, caFile)
		s.tls12 = true
		tlsConfig, err := wiringConfig(t, s).TLSConfig()
		if err != nil {
			t.Fatal(err)
		}
		// Readiness: Docker publishes the port before Mosquitto listens, so
		// wait for a handshake verified against this run's CA and mqtt.host;
		// an unrelated service cannot pass. The bound is a hang guard.
		addr := net.JoinHostPort(ip, strconv.Itoa(port))
		var conn *tls.Conn
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, tlsConfig)
			var verification *tls.CertificateVerificationError
			if err == nil {
				break
			}
			if errors.As(err, &verification) || time.Now().After(deadline) {
				t.Fatalf("the TLS 1.2 broker at %s gave no verified TLS handshake: %v", addr, err)
			}
		}
		version := conn.ConnectionState().Version
		_ = conn.Close()
		if version != tls.VersionTLS12 {
			t.Fatalf("listener negotiated %x although TLS 1.3 was offered; want a TLS 1.2-only listener", version)
		}
		integrationConnect(t, s)
		s.tls12 = false
		client, rec := wiringClient(t, s, false)
		err = client.Connect()
		errs, _ := rec.failures()
		if err == nil || len(errs) != 1 || !strings.Contains(errs[0].Error(), "protocol version") {
			t.Fatalf("the TLS 1.3 default must fail protocol negotiation with the TLS 1.2 listener: %v, %v", err, errs)
		}
	})
}

func integrationPort(t *testing.T, name string) int {
	t.Helper()
	portText := requiredIntegrationEnv(t, name)
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		t.Fatalf("%s must be a valid port, got %q", name, portText)
	}
	return port
}

func requiredIntegrationEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Skip("set " + name + " to run the real Mosquitto TLS integration")
	}
	return value
}
