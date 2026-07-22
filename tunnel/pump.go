package tunnel

import (
	"context"
	"errors"
	"io"
)

type ResolveTargets func(packet []byte) ([]string, error)
type SendPacket func(peerID string, packet []byte) error

// PumpOutbound reads IP packets emitted by the operating system, resolves
// their virtual destination, and sends a copy to every selected peer.
func PumpOutbound(ctx context.Context, device Device, resolve ResolveTargets, send SendPacket) error {
	buffer := make([]byte, 65535)
	for {
		n, err := device.ReadPacket(ctx, buffer)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if n <= 0 || n > len(buffer) {
			continue
		}
		packet := append([]byte(nil), buffer[:n]...)
		targets, err := resolve(packet)
		if err != nil {
			continue
		}
		for _, peerID := range targets {
			if err := send(peerID, packet); err != nil {
				return err
			}
		}
	}
}
