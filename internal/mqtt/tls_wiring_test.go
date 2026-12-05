package mqtt

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"
	"golang.org/x/net/proxy"

	"github.com/RainerGewalt/trailtransfer/internal/config"
)

// Docker-free TLS wiring checks for "make test": an in-process listener that
// speaks just enough MQTT 3.1.1 stands in for the broker, and every client is
// built from config.Load, BrokerURL and TLSConfig as cmd/trailtransfer does.

var wiringLoopback = []net.IP{net.IPv4(127, 0, 0, 1)}

type wiringCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newWiringCA(t *testing.T) *wiringCA {
	t.Helper()
	ca := &wiringCA{key: wiringKey(t)}
	tmpl := &x509.Certificate{SerialNumber: wiringSerial(t), Subject: pkix.Name{CommonName: "wiring CA " + wiringSecret()}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &ca.key.PublicKey, ca.key)
	if err == nil {
		ca.cert, err = x509.ParseCertificate(der)
	}
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func (ca *wiringCA) leaf(t *testing.T, dns []string, ips []net.IP, notAfter time.Time) tls.Certificate {
	t.Helper()
	key := wiringKey(t)
	tmpl := &x509.Certificate{SerialNumber: wiringSerial(t), NotBefore: notAfter.Add(-2 * time.Hour), NotAfter: notAfter, DNSNames: dns, IPAddresses: ips, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func (ca *wiringCA) file(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func wiringKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func wiringSerial(t *testing.T) *big.Int {
	t.Helper()
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	return serial.Add(serial, big.NewInt(1))
}

func wiringSecret() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// wiringConn is what the broker saw on one connection: the first byte before
// TLS (0x16 opens a TLS handshake, 0x10 is a plaintext MQTT CONNECT), the TLS
// outcome and the CONNECT credentials.
type wiringConn struct {
	first    byte
	version  uint16
	tlsErr   error
	connect  bool
	user     string
	password string
}

// wiringBroker is a TLS-only listener that answers CONNECT and PINGREQ.
type wiringBroker struct {
	ln       net.Listener
	server   *tls.Config
	user     string
	password string
	seen     chan wiringConn
	mu       sync.Mutex
	conns    []net.Conn
	closed   bool
}

func startWiringBroker(t *testing.T, cert tls.Certificate, maxVersion uint16, user, password string) *wiringBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, MaxVersion: maxVersion}
	b := &wiringBroker{ln: ln, server: server, user: user, password: password, seen: make(chan wiringConn, 32)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			if b.closed {
				_ = conn.Close()
			} else {
				b.conns = append(b.conns, conn)
				go b.handle(conn)
			}
			b.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		b.dropAll()
	})
	return b
}

func (b *wiringBroker) port() int { return b.ln.Addr().(*net.TCPAddr).Port }

// dropAll closes every open connection: the deterministic reconnect seam.
func (b *wiringBroker) dropAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, conn := range b.conns {
		_ = conn.Close()
	}
	b.conns = nil
}

func (b *wiringBroker) next(t *testing.T) wiringConn {
	t.Helper()
	select {
	case seen := <-b.seen:
		return seen
	case <-time.After(30 * time.Second):
		t.Fatal("no connection reached the test broker (hang guard)")
		return wiringConn{}
	}
}

func (b *wiringBroker) record(seen wiringConn) {
	select {
	case b.seen <- seen:
	default:
	}
}

type wiringPeeked struct {
	net.Conn
	r *bufio.Reader
}

func (p *wiringPeeked) Read(b []byte) (int, error) { return p.r.Read(b) }

func (b *wiringBroker) handle(raw net.Conn) {
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(time.Minute))
	in := bufio.NewReader(raw)
	first, err := in.Peek(1)
	if err != nil {
		return
	}
	seen := wiringConn{first: first[0]}
	conn := tls.Server(&wiringPeeked{raw, in}, b.server)
	if seen.tlsErr = conn.Handshake(); seen.tlsErr != nil {
		b.record(seen)
		return
	}
	seen.version = conn.ConnectionState().Version
	r := bufio.NewReader(conn)
	kind, body, err := readWiringPacket(r)
	if seen.connect = err == nil && kind == 1; !seen.connect {
		b.record(seen)
		return
	}
	seen.user, seen.password = parseWiringConnect(body)
	code := byte(0)
	if b.user != "" && (seen.user != b.user || seen.password != b.password) {
		code = 5
	}
	b.record(seen)
	if _, err := conn.Write([]byte{0x20, 2, 0, code}); err != nil || code != 0 {
		return
	}
	for {
		kind, _, err := readWiringPacket(r)
		if err != nil || kind == 14 {
			return
		}
		if kind == 12 {
			_, _ = conn.Write([]byte{0xd0, 0})
		}
	}
}

func readWiringPacket(r *bufio.Reader) (byte, []byte, error) {
	header, err := r.ReadByte()
	length, shift := 0, 0
	for err == nil {
		var digit byte
		if digit, err = r.ReadByte(); err == nil {
			length |= int(digit&0x7f) << shift
			shift += 7
			if digit&0x80 == 0 {
				break
			}
		}
	}
	if err != nil {
		return 0, nil, err
	}
	body := make([]byte, length)
	_, err = io.ReadFull(r, body)
	return header >> 4, body, err
}

// parseWiringConnect returns the user name and password of a CONNECT body.
func parseWiringConnect(body []byte) (user, password string) {
	field := func() string {
		if len(body) < 2 {
			return ""
		}
		n := int(body[0])<<8 | int(body[1])
		if len(body) < 2+n {
			body = nil
			return ""
		}
		value := string(body[2 : 2+n])
		body = body[2+n:]
		return value
	}
	if field(); len(body) < 4 {
		return "", ""
	}
	flags := body[1]
	body = body[4:]
	field()
	if flags&0x04 != 0 {
		field()
		field()
	}
	if flags&0x80 != 0 {
		user = field()
	}
	if flags&0x40 != 0 {
		password = field()
	}
	return user, password
}

type wiringSettings struct {
	host     string
	port     int
	caFile   string
	tls12    bool
	user     string
	password string
	enabled  bool
}

func wiringTLS(host string, port int, caFile string) wiringSettings {
	return wiringSettings{host: host, port: port, caFile: caFile, enabled: true}
}

// wiringConfig loads s with config.Load, the overriding environment cleared,
// so BrokerURL and TLSConfig are the production ones.
func wiringConfig(t *testing.T, s wiringSettings) *config.Config {
	t.Helper()
	// Localhost tests dial directly, as the worker does without all_proxy.
	t.Setenv("all_proxy", "")
	for _, name := range []string{"WORKER_ID", "MQTT_HOST", "MQTT_PORT", "MQTT_USERNAME", "MQTT_PASSWORD", "MQTT_TLS_ENABLED", "MQTT_TLS_CA_FILE", "MQTT_TLS_ALLOW_TLS12_FALLBACK", "POLICY_FILE", "RCLONE_CONFIG"} {
		t.Setenv("TRAILTRANSFER_"+name, "")
	}
	file := fmt.Sprintf("worker_id: wiring\npolicy_file: /unused/policy.yaml\nrclone_config: /unused/rclone.conf\nmqtt:\n  host: %q\n  port: %d\n  username: %q\n  password: %q\n  tls:\n    enabled: %t\n    ca_file: %q\n    allow_tls12_fallback: %t\n", s.host, s.port, s.user, s.password, s.enabled, s.caFile, s.tls12)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

type wiringRecorder struct {
	mu   sync.Mutex
	errs []error
	log  bytes.Buffer
}

func (r *wiringRecorder) failures() ([]error, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.errs...), r.log.String()
}

// wiringClient builds the client as cmd/trailtransfer does: Options from the
// loaded configuration and the same OnConnectError log line. retry selects
// New's initial-connect retry or a single attempt whose error Connect returns.
func wiringClient(t *testing.T, s wiringSettings, retry bool) (*Client, *wiringRecorder) {
	t.Helper()
	cfg := wiringConfig(t, s)
	tlsConfig, err := cfg.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	keepAlive := time.Duration(cfg.MQTT.KeepAliveSeconds) * time.Second
	client := newClient(Options{Broker: cfg.BrokerURL(), ClientID: "tls-test-" + wiringSecret(), Username: cfg.MQTT.Username, Password: cfg.MQTT.Password, KeepAlive: keepAlive, TLSConfig: tlsConfig}, retry)
	rec := &wiringRecorder{}
	logger := slog.New(slog.NewTextHandler(&rec.log, nil))
	client.OnConnectError(func(err error) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.errs = append(rec.errs, err)
		logger.Error(DescribeConnectError(err), "broker", cfg.BrokerURL(), "error", err)
	})
	t.Cleanup(client.Disconnect)
	return client, rec
}

func isUnknownAuthority(err error) bool {
	var target x509.UnknownAuthorityError
	return errors.As(err, &target)
}

func isHostnameError(err error) bool {
	var target x509.HostnameError
	return errors.As(err, &target)
}

func isExpired(err error) bool {
	var invalid x509.CertificateInvalidError
	return errors.As(err, &invalid) && invalid.Reason == x509.Expired
}

// isAuthRefusal reports an MQTT CONNACK refusal of the credentials (return
// code 4 or 5), as Paho returns it from Connect.
func isAuthRefusal(err error) bool {
	return errors.Is(err, packets.ErrorRefusedNotAuthorised) || errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword)
}

// plainRecorder is a plaintext-only MQTT listener: it accepts a plaintext
// CONNECT, so a client that fell back to plaintext would connect, and it
// records the first byte of every connection.
type plainRecorder struct {
	ln    net.Listener
	first chan byte
}

func startPlainRecorder(t *testing.T) *plainRecorder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &plainRecorder{ln: ln, first: make(chan byte, 16)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return p
}

func (p *plainRecorder) port() int { return p.ln.Addr().(*net.TCPAddr).Port }

func (p *plainRecorder) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	r := bufio.NewReader(conn)
	first, err := r.Peek(1)
	if err != nil {
		return
	}
	select {
	case p.first <- first[0]:
	default:
	}
	if first[0] != 0x10 {
		return
	}
	if _, _, err := readWiringPacket(r); err == nil {
		_, _ = conn.Write([]byte{0x20, 2, 0, 0})
		_, _ = io.Copy(io.Discard, r)
	}
}

// wiringProxy is a proxy.Dialer that records where it was asked to dial.
type wiringProxy struct {
	mu    sync.Mutex
	addrs []string
}

func (p *wiringProxy) Dial(network, addr string) (net.Conn, error) {
	p.mu.Lock()
	p.addrs = append(p.addrs, addr)
	p.mu.Unlock()
	return net.Dial(network, addr)
}

// expectVerificationFailure connects once and requires exactly one failed
// certificate check with the given cause, logged as such, password-free.
func expectVerificationFailure(t *testing.T, s wiringSettings, cause func(error) bool) {
	t.Helper()
	client, rec := wiringClient(t, s, false)
	err := client.Connect()
	errs, logged := rec.failures()
	var verification *tls.CertificateVerificationError
	if err == nil || len(errs) != 1 || !errors.As(errs[0], &verification) || !cause(errs[0]) {
		t.Fatalf("Connect() = %v, TLS failures %v; want one certificate failure with the expected cause", err, errs)
	}
	if !strings.Contains(logged, "mqtt TLS certificate verification failed") || (s.password != "" && strings.Contains(logged+err.Error(), s.password)) {
		t.Fatal("not logged as a certificate failure, or the password was logged")
	}
}

func TestTLSWiring(t *testing.T) {
	ca, other := newWiringCA(t), newWiringCA(t)
	caFile := ca.file(t)
	valid := ca.leaf(t, nil, wiringLoopback, time.Now().Add(time.Hour))
	start := func(t *testing.T, cert tls.Certificate, maxVersion uint16, user, password string) (*wiringBroker, wiringSettings) {
		b := startWiringBroker(t, cert, maxVersion, user, password)
		return b, wiringTLS("127.0.0.1", b.port(), caFile)
	}

	t.Run("IP SAN, then a reconnect that stays on TLS", func(t *testing.T) {
		b, s := start(t, valid, tls.VersionTLS13, "", "")
		if got := wiringConfig(t, s).BrokerURL(); got != fmt.Sprintf("ssl://127.0.0.1:%d", b.port()) {
			t.Fatalf("BrokerURL() = %q", got)
		}
		client, rec := wiringClient(t, s, true)
		connected := make(chan struct{}, 8)
		client.OnConnect(func(*Client) {
			select {
			case connected <- struct{}{}:
			default:
			}
		})
		go func() { _ = client.Connect() }()
		for i := 1; i <= 2; i++ {
			select {
			case <-connected:
			case <-time.After(30 * time.Second):
				t.Fatalf("connection %d not established (hang guard)", i)
			}
			if seen := b.next(t); seen.first != 0x16 || seen.version != tls.VersionTLS13 || !seen.connect {
				t.Fatalf("connection %d: broker saw %+v, want MQTT inside TLS 1.3", i, seen)
			}
			if i == 1 {
				b.dropAll()
			}
		}
		if errs, _ := rec.failures(); len(errs) != 0 {
			t.Fatalf("unexpected TLS failures: %v", errs)
		}
	})
	t.Run("unknown CA, with credentials that must not be logged", func(t *testing.T) {
		_, s := start(t, other.leaf(t, nil, wiringLoopback, time.Now().Add(time.Hour)), tls.VersionTLS13, "", "")
		s.user, s.password = "tls-user", wiringSecret()
		expectVerificationFailure(t, s, isUnknownAuthority)
	})
	t.Run("certificate for another host", func(t *testing.T) {
		_, s := start(t, ca.leaf(t, []string{"broker.invalid"}, nil, time.Now().Add(time.Hour)), tls.VersionTLS13, "", "")
		expectVerificationFailure(t, s, isHostnameError)
	})
	t.Run("expired certificate", func(t *testing.T) {
		_, s := start(t, ca.leaf(t, nil, wiringLoopback, time.Now().Add(-time.Hour)), tls.VersionTLS13, "", "")
		expectVerificationFailure(t, s, isExpired)
	})
	t.Run("TLS 1.2-only endpoint needs allow_tls12_fallback", func(t *testing.T) {
		b, s := start(t, valid, tls.VersionTLS12, "", "")
		s.tls12 = true
		if client, _ := wiringClient(t, s, false); client.Connect() != nil || b.next(t).version != tls.VersionTLS12 {
			t.Fatal("allow_tls12_fallback must accept a TLS 1.2-only endpoint")
		}
		s.tls12 = false
		client, rec := wiringClient(t, s, false)
		err := client.Connect()
		errs, logged := rec.failures()
		if err == nil || len(errs) != 1 || !strings.Contains(errs[0].Error(), "protocol version") || !strings.Contains(logged, "mqtt TLS connection attempt failed") || b.next(t).tlsErr == nil {
			t.Fatalf("the TLS 1.3 default must refuse TLS 1.2: %v, %v", err, errs)
		}
	})
	t.Run("plaintext MQTT client against the TLS-only listener", func(t *testing.T) {
		b, s := start(t, valid, tls.VersionTLS13, "", "")
		s.enabled, s.caFile = false, ""
		client, rec := wiringClient(t, s, false)
		err := client.Connect()
		seen := b.next(t)
		errs, _ := rec.failures()
		var header tls.RecordHeaderError
		if err == nil || len(errs) != 0 || seen.first != 0x10 || !errors.As(seen.tlsErr, &header) {
			t.Fatalf("Connect() = %v; broker saw %+v; want a plaintext CONNECT refused as non-TLS", err, seen)
		}
	})
	t.Run("credentials over TLS are checked; a wrong password is an MQTT auth refusal", func(t *testing.T) {
		password := wiringSecret()
		b, s := start(t, valid, tls.VersionTLS13, "tls-user", password)
		s.user, s.password = "tls-user", password
		if client, _ := wiringClient(t, s, false); client.Connect() != nil || b.next(t).password != password {
			t.Fatal("authenticated TLS connection failed")
		}
		s.password = wiringSecret()
		client, rec := wiringClient(t, s, false)
		err := client.Connect()
		seen := b.next(t)
		errs, logged := rec.failures()
		if !isAuthRefusal(err) || !seen.connect || seen.version != tls.VersionTLS13 || len(errs) != 0 {
			t.Fatal("Connect() did not fail with an MQTT authentication refusal after a completed TLS handshake")
		}
		if strings.Contains(err.Error()+logged, password) || strings.Contains(err.Error()+logged, s.password) {
			t.Fatal("a password appears in the Connect error or the OnConnectError log line")
		}
	})
	t.Run("TLS client against a plaintext-only listener sends only TLS, also on retry", func(t *testing.T) {
		plain := startPlainRecorder(t)
		client, rec := wiringClient(t, wiringTLS("127.0.0.1", plain.port(), caFile), true)
		connected := make(chan struct{}, 1)
		client.OnConnect(func(*Client) {
			select {
			case connected <- struct{}{}:
			default:
			}
		})
		done := make(chan error, 1)
		go func() { done <- client.Connect() }()
		// Each attempt is a signal from the listener; Paho's initial-connect
		// retry (every 5 seconds) produces the second. The bound is a hang guard.
		for i := 1; i <= 2; i++ {
			select {
			case first := <-plain.first:
				if first != 0x16 {
					t.Fatalf("attempt %d began with %#x; want a TLS ClientHello (0x16), never a plaintext CONNECT (0x10)", i, first)
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("attempt %d never reached the listener (hang guard)", i)
			}
		}
		select {
		case <-connected:
			t.Fatal("the TLS client connected to a plaintext-only listener")
		default:
		}
		if errs, _ := rec.failures(); len(errs) == 0 {
			t.Fatal("failed TLS attempts were not reported to OnConnectError")
		}
		// Stop the initial-connect retry before the next test: Connect must
		// return once the client is disconnected. The bound is a hang guard.
		client.Disconnect()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("Connect did not return after Disconnect; the initial retry is still running")
		}
	})
	t.Run("all_proxy routes the TLS connection through the proxy dialer", func(t *testing.T) {
		b, s := start(t, valid, tls.VersionTLS13, "", "")
		tlsConfig, err := wiringConfig(t, s).TLSConfig()
		if err != nil {
			t.Fatal(err)
		}
		via := &wiringProxy{}
		uri := &url.URL{Scheme: "ssl", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(b.port()))}
		conn, err := dialTLSVia(uri, tlsConfig, "socks5://proxy.invalid:1080", func() proxy.Dialer { return via })
		if err != nil {
			t.Fatalf("dial through the proxy dialer: %v", err)
		}
		_ = conn.Close()
		via.mu.Lock()
		addrs := append([]string(nil), via.addrs...)
		via.mu.Unlock()
		if len(addrs) != 1 || addrs[0] != uri.Host {
			t.Fatalf("proxy dialer saw %v, want one dial to %s", addrs, uri.Host)
		}
		if seen := b.next(t); seen.first != 0x16 || seen.version != tls.VersionTLS13 || seen.tlsErr != nil {
			t.Fatalf("broker saw %+v; want a TLS 1.3 handshake through the proxy dialer", seen)
		}
	})
}
