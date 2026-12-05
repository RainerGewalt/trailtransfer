// Package mqtt wraps the Paho MQTT client with the single outbound connection,
// auto-reconnect, credentials and Last-Will behaviour TrailTransfer needs.
package mqtt

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"golang.org/x/net/proxy"
)

// Options configures the client.
type Options struct {
	Broker     string
	ClientID   string
	Username   string
	Password   string
	KeepAlive  time.Duration
	TLSConfig  *tls.Config
	LWTTopic   string
	LWTPayload []byte
}

// Client is a thin wrapper exposing just the publish/subscribe surface the
// worker uses.
type Client struct {
	c              paho.Client
	onConnect      func(*Client)
	onConnectError func(error)
	transportErr   error
}

// ErrTransportMismatch reports a broker scheme that does not match the TLS
// configuration: TLS requires ssl://, and ssl:// requires TLS. Connect then
// fails without contacting the broker.
var ErrTransportMismatch = errors.New("mqtt: broker scheme and TLS configuration do not match")

// New builds an (unconnected) client. Call OnConnect before Connect to register
// a handler that runs on every successful (re)connect.
func New(o Options) *Client {
	return newClient(o, true)
}

func newClient(o Options, retryInitialConnect bool) *Client {
	cl := &Client{transportErr: checkTransport(o.Broker, o.TLSConfig)}
	opts := paho.NewClientOptions().
		AddBroker(o.Broker).
		SetClientID(o.ClientID).
		SetKeepAlive(o.KeepAlive).
		SetCleanSession(true).
		SetAutoReconnect(true).
		SetConnectRetry(retryInitialConnect).
		SetConnectRetryInterval(5 * time.Second).
		SetMaxReconnectInterval(60 * time.Second)

	if o.Username != "" {
		opts.SetUsername(o.Username)
		opts.SetPassword(o.Password)
	}
	if o.TLSConfig != nil {
		opts.SetTLSConfig(o.TLSConfig)
		// Paho's own dialer is replaced so that every failed TLS attempt, on
		// the first connect and on each reconnect, reaches OnConnectError,
		// and so that this client has no path to a plaintext connection.
		tlsConfig := o.TLSConfig
		opts.SetCustomOpenConnectionFn(func(uri *url.URL, _ paho.ClientOptions) (net.Conn, error) {
			conn, err := dialTLS(uri, tlsConfig)
			if err != nil && cl.onConnectError != nil {
				cl.onConnectError(err)
			}
			return conn, err
		})
	}
	if o.LWTTopic != "" {
		opts.SetBinaryWill(o.LWTTopic, o.LWTPayload, 1, true)
	}
	opts.SetOnConnectHandler(func(paho.Client) {
		if cl.onConnect != nil {
			cl.onConnect(cl)
		}
	})

	cl.c = paho.NewClient(opts)
	return cl
}

// OnConnect registers a handler invoked on each successful (re)connect, e.g. to
// (re)subscribe and republish retained health/capabilities.
func (c *Client) OnConnect(f func(*Client)) { c.onConnect = f }

// OnConnectError registers a handler for the error of every failed attempt
// to open the TLS connection, on the first connect and on each reconnect.
// The client keeps retrying as before, over TLS only. Without TLS it is not
// called. Register it before Connect.
func (c *Client) OnConnectError(f func(error)) { c.onConnectError = f }

// DescribeConnectError returns the log message for an OnConnectError error.
func DescribeConnectError(err error) string {
	var verification *tls.CertificateVerificationError
	if errors.As(err, &verification) {
		return "mqtt TLS certificate verification failed"
	}
	return "mqtt TLS connection attempt failed"
}

// tlsDialTimeout matches Paho's default connect timeout.
const tlsDialTimeout = 30 * time.Second

// dialTLS opens a verified TLS connection to an ssl:// broker and refuses
// any other scheme before dialling. Like Paho v1.5.1's ssl:// path, it
// tunnels through proxy.FromEnvironment when all_proxy is set and otherwise
// dials with tls.DialWithDialer.
func dialTLS(uri *url.URL, config *tls.Config) (net.Conn, error) {
	return dialTLSVia(uri, config, os.Getenv("all_proxy"), proxy.FromEnvironment)
}

// dialTLSVia is dialTLS with the all_proxy value and the proxy dialer passed
// in, so that the proxy path can be tested without process-wide proxy state.
func dialTLSVia(uri *url.URL, config *tls.Config, allProxy string, viaProxy func() proxy.Dialer) (net.Conn, error) {
	if uri.Scheme != "ssl" {
		return nil, fmt.Errorf("%w: refusing scheme %q without TLS", ErrTransportMismatch, uri.Scheme)
	}
	if allProxy == "" {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: tlsDialTimeout}, "tcp", uri.Host, config)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
	raw, err := viaProxy().Dial("tcp", uri.Host)
	if err != nil {
		return nil, err
	}
	conn := tls.Client(raw, config)
	ctx, cancel := context.WithTimeout(context.Background(), tlsDialTimeout)
	defer cancel()
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return conn, nil
}

// checkTransport allows tcp:// without TLS and ssl:// with TLS only.
func checkTransport(broker string, tlsConfig *tls.Config) error {
	u, err := url.Parse(broker)
	switch {
	case err != nil:
		return fmt.Errorf("%w: the broker URL cannot be parsed", ErrTransportMismatch)
	case tlsConfig != nil && u.Scheme != "ssl":
		return fmt.Errorf("%w: TLS needs an ssl:// broker, not %q", ErrTransportMismatch, u.Scheme)
	case tlsConfig == nil && u.Scheme != "tcp":
		return fmt.Errorf("%w: broker scheme %q without TLS", ErrTransportMismatch, u.Scheme)
	}
	return nil
}

// Connect blocks until the first connection succeeds or errors.
func (c *Client) Connect() error {
	if c.transportErr != nil {
		return c.transportErr
	}
	tok := c.c.Connect()
	tok.Wait()
	return tok.Error()
}

// publishTimeout bounds the wait for a broker confirmation. A job must not
// hang on a status message because the broker is away.
const publishTimeout = 10 * time.Second

// ErrNotConnected reports that there is no broker connection right now.
var ErrNotConnected = errors.New("mqtt: not connected to the broker")

// ErrNotConfirmed reports that the broker did not confirm a publish in time.
// The client may still deliver the message after a reconnect.
var ErrNotConfirmed = errors.New("mqtt: publish not confirmed by the broker in time")

// Publish sends a message and waits up to publishTimeout for the broker's
// confirmation (QoS 1) or the handoff (QoS 0).
func (c *Client) Publish(topic string, qos byte, retain bool, payload []byte) error {
	if !c.c.IsConnectionOpen() {
		// Nothing is queued for later here: sealed records are published
		// from the journal by the outbox, and status, progress and log
		// messages describe a moment that has passed by the time the
		// broker is back.
		return ErrNotConnected
	}
	tok := c.c.Publish(topic, qos, retain, payload)
	if !tok.WaitTimeout(publishTimeout) {
		return ErrNotConfirmed
	}
	return tok.Error()
}

// IsConnected reports whether the client has a broker connection right now.
func (c *Client) IsConnected() bool { return c.c.IsConnectionOpen() }

// Subscribe registers a callback for a topic filter.
func (c *Client) Subscribe(topic string, qos byte, cb func(topic string, payload []byte)) error {
	tok := c.c.Subscribe(topic, qos, func(_ paho.Client, m paho.Message) {
		cb(m.Topic(), m.Payload())
	})
	tok.Wait()
	return tok.Error()
}

// Disconnect publishes nothing and closes the connection, waiting up to 250ms.
func (c *Client) Disconnect() { c.c.Disconnect(250) }
