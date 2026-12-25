// Package outbounddns applies the optional process-wide outbound HTTP DNS
// override used by the Termux launcher. An unset override leaves Go unchanged.
//
// Several addresses cover one failure only: an address no connection can be
// made to is passed over for the next. A UDP connection needs no answer from
// the server, so one that is silent still counts as connected and its queries
// time out there; the later addresses are not asked. The two failures read
// differently (dialFailure, noAnswer).
package outbounddns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// ConfigureOutboundDNSServers carries AC1's outbound resolver into AC2.
// Call before managed downloads, provider requests or update clients are made.
func ConfigureOutboundDNSServers(raw string) bool {
	servers := normalizeDNSServers(raw)
	if len(servers) == 0 {
		return false
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = outboundDialer(servers).DialContext
	http.DefaultTransport = transport
	http.DefaultClient = &http.Client{Transport: transport}
	return true
}

func outboundDialer(servers []string) *net.Dialer {
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialer := net.Dialer{}
			var lastErr error
			for _, server := range servers {
				conn, err := dialer.DialContext(ctx, network, server)
				if err == nil {
					return named(conn, server), nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, &dialFailure{servers: servers, err: lastErr}
			}
			return dialer.DialContext(ctx, network, address)
		},
	}
	return &net.Dialer{Resolver: resolver, Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
}

// dialFailure: no configured server could be connected to.
type dialFailure struct {
	servers []string
	err     error // the last server's
}

func (e *dialFailure) Error() string {
	return fmt.Sprintf("no configured DNS server could be connected to (%s): %v", strings.Join(e.servers, ", "), e.err)
}
func (e *dialFailure) Unwrap() error   { return e.err }
func (e *dialFailure) Timeout() bool   { return timedOut(e.err) }
func (e *dialFailure) Temporary() bool { return temporary(e.err) }

// noAnswer: the server was connected to but its answer did not come in time.
type noAnswer struct {
	server string
	err    error
}

func (e *noAnswer) Error() string {
	return fmt.Sprintf("configured DNS server %s was connected to but did not answer in time: %v", e.server, e.err)
}
func (e *noAnswer) Unwrap() error   { return e.err }
func (e *noAnswer) Timeout() bool   { return true }
func (e *noAnswer) Temporary() bool { return temporary(e.err) }

func timedOut(err error) bool {
	var n net.Error
	return errors.As(err, &n) && n.Timeout()
}

// temporary is what the resolver reads of a dial or read error to choose its
// next step; the wrapped error's own answer is passed on.
func temporary(err error) bool {
	var t interface{ Temporary() bool }
	return errors.As(err, &t) && t.Temporary()
}

// named makes the connection's read timeouts name the configured server: the
// resolver itself names the system's server, which was never asked. A UDP
// connection stays a net.PacketConn, by which the resolver tells UDP from TCP.
func named(conn net.Conn, server string) net.Conn {
	if udp, ok := conn.(*net.UDPConn); ok {
		return &udpServer{udp, server}
	}
	return &streamServer{conn, server}
}

type udpServer struct {
	*net.UDPConn
	server string
}

func (c *udpServer) Read(b []byte) (int, error) {
	n, err := c.UDPConn.Read(b)
	return n, answerError(err, c.server)
}

type streamServer struct {
	net.Conn
	server string
}

func (c *streamServer) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	return n, answerError(err, c.server)
}

func answerError(err error, server string) error {
	if err != nil && timedOut(err) {
		return &noAnswer{server: server, err: err}
	}
	return err
}

func normalizeDNSServers(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if server := normalizeDNSServer(strings.TrimSpace(part)); server != "" {
			out = append(out, server)
		}
	}
	return out
}

func normalizeDNSServer(raw string) string {
	if raw == "" {
		return ""
	}
	if host, port, err := net.SplitHostPort(raw); err == nil && host != "" && port != "" {
		return net.JoinHostPort(host, port)
	}
	if ip := net.ParseIP(raw); ip != nil {
		return net.JoinHostPort(raw, "53")
	}
	if strings.Contains(raw, ":") {
		return ""
	}
	return net.JoinHostPort(raw, "53")
}
