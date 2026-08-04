package relay

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	quic "github.com/quic-go/quic-go"
	"virtual-lan/transport/packet"
)

func TestQUICHubRegistersAndForwardsDatagrams(t *testing.T) {
	certificate := testQUICCertificate(t)
	listener, err := quic.ListenAddr("127.0.0.1:0", &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certificate}, NextProtos: []string{QUICALPN},
	}, &quic.Config{EnableDatagrams: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	hub := NewAuthorizedQUICHub(func(_, _, credential string) bool { return credential == "ticket" }, time.Minute)
	serverContext, cancelServer := context.WithCancel(context.Background())
	t.Cleanup(cancelServer)
	go func() {
		for {
			conn, err := listener.Accept(serverContext)
			if err != nil {
				return
			}
			go hub.ServeConn(conn.Context(), conn)
		}
	}()

	alice := dialTestQUIC(t, listener.Addr().String())
	bob := dialTestQUIC(t, listener.Addr().String())
	registerTestQUIC(t, alice, "alice")
	registerTestQUIC(t, bob, "bob")

	inner, err := packet.Encode(packet.Packet{Type: packet.TypeData, Room: "room", Source: "alice", Target: "bob", Payload: []byte("encrypted")})
	if err != nil {
		t.Fatal(err)
	}
	outer, err := packet.Encode(packet.Packet{Type: packet.TypeRelayData, Room: "room", Source: "alice", Target: "bob", Payload: inner})
	if err != nil {
		t.Fatal(err)
	}
	if err := alice.SendDatagram(outer); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	received, err := bob.ReceiveDatagram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	value, err := packet.Decode(received)
	if err != nil || value.Type != packet.TypeData || value.Source != "alice" || string(value.Payload) != "encrypted" {
		t.Fatalf("received=%#v err=%v", value, err)
	}
}

func dialTestQUIC(t *testing.T, address string) *quic.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := quic.DialAddr(ctx, address, &tls.Config{
		MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, NextProtos: []string{QUICALPN}, // test-only certificate
	}, &quic.Config{EnableDatagrams: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseWithError(0, "test complete") })
	return conn
}

func registerTestQUIC(t *testing.T, conn *quic.Conn, node string) {
	t.Helper()
	registration, err := packet.Encode(packet.Packet{Type: packet.TypeRelayRegister, Room: "room", Source: node, Token: "ticket"})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SendDatagram(registration); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	datagram, err := conn.ReceiveDatagram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := packet.Decode(datagram)
	if err != nil || ack.Type != packet.TypeRelayReady || ack.Target != node {
		t.Fatalf("ack=%#v err=%v", ack, err)
	}
}

func testQUICCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
