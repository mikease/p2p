package wireguard

import (
	"bytes"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
)

func TestBindSendAndInject(t *testing.T) {
	sent := make(chan []byte, 1)
	bind := NewBind(1, func(peerID string, datagram []byte) error {
		if peerID != "bob" {
			t.Fatalf("unexpected peer %q", peerID)
		}
		sent <- append([]byte(nil), datagram...)
		return nil
	})
	receivers, _, err := bind.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, _ := bind.ParseEndpoint("bob")
	if err := bind.Send([][]byte{[]byte("out")}, endpoint); err != nil {
		t.Fatal(err)
	}
	if got := <-sent; !bytes.Equal(got, []byte("out")) {
		t.Fatalf("sent %q", got)
	}
	if err := bind.Inject("alice", []byte("in")); err != nil {
		t.Fatal(err)
	}
	packets := [][]byte{make([]byte, 32)}
	sizes := make([]int, 1)
	endpoints := make([]conn.Endpoint, 1)
	done := make(chan error, 1)
	go func() {
		_, err := receivers[0](packets, sizes, endpoints)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil || string(packets[0][:sizes[0]]) != "in" || endpoints[0].DstToString() != "alice" {
			t.Fatalf("receive data=%q endpoint=%v err=%v", packets[0][:sizes[0]], endpoints[0], err)
		}
	case <-time.After(time.Second):
		t.Fatal("receive timed out")
	}
}

func TestBindRejectsEndpointConfigInjection(t *testing.T) {
	bind := NewBind(1, nil)
	for _, value := range []string{"", "bob\nprivate_key=bad", "bob\x00bad", "bob\rbad"} {
		if _, err := bind.ParseEndpoint(value); err == nil {
			t.Fatalf("expected endpoint %q to be rejected", value)
		}
	}
}
