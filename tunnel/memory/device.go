// Package memory provides a deterministic in-memory TUN device for tests.
package memory

import (
	"context"
	"errors"
	"io"
	"sync"
)

type Device struct {
	outbound chan []byte
	inbound  chan []byte
	closed   chan struct{}
	once     sync.Once
}

func New(queue int) *Device {
	return &Device{
		outbound: make(chan []byte, queue),
		inbound:  make(chan []byte, queue),
		closed:   make(chan struct{}),
	}
}

func (d *Device) ReadPacket(ctx context.Context, dst []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-d.closed:
		return 0, io.EOF
	case packet := <-d.outbound:
		if len(packet) > len(dst) {
			return 0, errors.New("destination buffer is too small")
		}
		return copy(dst, packet), nil
	}
}

func (d *Device) WritePacket(ctx context.Context, packet []byte) error {
	copyPacket := append([]byte(nil), packet...)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.closed:
		return io.EOF
	case d.inbound <- copyPacket:
		return nil
	}
}

func (d *Device) Close() error {
	d.once.Do(func() { close(d.closed) })
	return nil
}

// InjectOutbound simulates an IP packet emitted by the operating system.
func (d *Device) InjectOutbound(ctx context.Context, packet []byte) error {
	copyPacket := append([]byte(nil), packet...)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.closed:
		return io.EOF
	case d.outbound <- copyPacket:
		return nil
	}
}

// ReceiveInbound returns a packet injected into the virtual operating system.
func (d *Device) ReceiveInbound(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-d.closed:
		return nil, io.EOF
	case packet := <-d.inbound:
		return packet, nil
	}
}
