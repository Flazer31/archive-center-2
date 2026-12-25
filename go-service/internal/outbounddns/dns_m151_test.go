package outbounddns

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// unreachable is refused before any packet: no such port exists.
const unreachable = "127.0.0.1:99999"

// silentDNS accepts packets and never answers, as a filtered server does.
func silentDNS(t *testing.T) net.PacketConn {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// A server no connection can be made to is passed over for the next one.
func TestM151DialFailureUsesNextServer(t *testing.T) {
	dns := startDNS(t)
	d := outboundDialer([]string{unreachable, dns.conn.LocalAddr().String()})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	addrs, err := d.Resolver.LookupHost(ctx, "next.ac2.invalid.")
	if err != nil || len(addrs) != 1 || addrs[0] != "127.0.0.1" {
		t.Fatalf("lookup: %v %v", addrs, err)
	}
	dns.assertLookup(t, "next.ac2.invalid")
}

// With none reachable the error names the configured servers.
func TestM151AllDialsFailNamesServers(t *testing.T) {
	d := outboundDialer([]string{unreachable, "127.0.0.1:99998"})
	_, err := d.Resolver.Dial(t.Context(), "udp", "unused.invalid:53")
	var failed *dialFailure
	if !errors.As(err, &failed) || !strings.Contains(err.Error(), unreachable) || !strings.Contains(err.Error(), "127.0.0.1:99998") {
		t.Fatalf("dial failure: %v", err)
	}
}

// A silent first server counts as connected: the read times out, the error
// says which server did not answer, and the second server is never asked
// (no failover on a timeout is claimed).
func TestM151SilentServerIsNotADialFailure(t *testing.T) {
	silent, second := silentDNS(t), startDNS(t)
	d := outboundDialer([]string{silent.LocalAddr().String(), second.conn.LocalAddr().String()})
	conn, err := d.Resolver.Dial(t.Context(), "udp", "unused.invalid:53")
	if err != nil {
		t.Fatalf("a UDP dial needs no answer: %v", err)
	}
	defer conn.Close()
	if _, ok := conn.(net.PacketConn); !ok || conn.RemoteAddr().String() != silent.LocalAddr().String() {
		t.Fatalf("connection %T to %s", conn, conn.RemoteAddr())
	}
	if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Read(make([]byte, 16))
	var missing *noAnswer
	var network net.Error
	if !errors.As(err, &missing) || !errors.As(err, &network) || !network.Timeout() || !strings.Contains(err.Error(), silent.LocalAddr().String()) {
		t.Fatalf("read: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := d.Resolver.LookupHost(ctx, "silent.ac2.invalid."); err == nil {
		t.Fatal("a silent server gave an address")
	}
	second.mu.Lock()
	defer second.mu.Unlock()
	if len(second.queries) != 0 {
		t.Fatalf("the second server was asked: %v", second.queries)
	}
}
