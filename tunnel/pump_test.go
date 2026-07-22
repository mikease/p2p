package tunnel_test

import (
	"context"
	"testing"
	"time"

	"virtual-lan/tunnel"
	"virtual-lan/tunnel/memory"
)

func TestPumpOutboundCopiesPacketToResolvedPeers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	device := memory.New(1)
	sent := make(chan string, 2)
	go func() {
		_ = tunnel.PumpOutbound(ctx, device,
			func(packet []byte) ([]string, error) { return []string{"a", "b"}, nil },
			func(peerID string, packet []byte) error {
				sent <- peerID + ":" + string(packet)
				return nil
			})
	}()
	if err := device.InjectOutbound(ctx, []byte("packet")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"a:packet", "b:packet"} {
		select {
		case got := <-sent:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for pumped packet")
		}
	}
}
