package wireguard

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"

	wgtun "golang.zx2c4.com/wireguard/tun"
	"virtual-lan/tunnel"
)

type InterceptFunc func(packet []byte) (consumed bool, err error)

// Adapter exposes virtual-lan's packet device as a wireguard-go TUN device.
type Adapter struct {
	device    tunnel.Device
	name      string
	mtu       int
	intercept InterceptFunc
	ctx       context.Context
	cancel    context.CancelFunc
	events    chan wgtun.Event
	once      sync.Once
}

func NewAdapter(device tunnel.Device, name string, mtu int, intercept InterceptFunc) *Adapter {
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan wgtun.Event, 2)
	events <- wgtun.EventUp
	return &Adapter{
		device: device, name: name, mtu: mtu, intercept: intercept,
		ctx: ctx, cancel: cancel, events: events,
	}
}

func (a *Adapter) File() *os.File             { return nil }
func (a *Adapter) MTU() (int, error)          { return a.mtu, nil }
func (a *Adapter) Name() (string, error)      { return a.name, nil }
func (a *Adapter) Events() <-chan wgtun.Event { return a.events }
func (a *Adapter) BatchSize() int             { return 1 }

func (a *Adapter) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	if len(bufs) == 0 || len(sizes) == 0 || offset < 0 || offset >= len(bufs[0]) {
		return 0, errors.New("invalid WireGuard TUN read buffers")
	}
	for {
		n, err := a.device.ReadPacket(a.ctx, bufs[0][offset:])
		if err != nil {
			return 0, err
		}
		packet := bufs[0][offset : offset+n]
		if a.intercept != nil {
			consumed, err := a.intercept(packet)
			if err != nil {
				return 0, err
			}
			if consumed {
				continue
			}
		}
		sizes[0] = n
		return 1, nil
	}
}

func (a *Adapter) Write(bufs [][]byte, offset int) (int, error) {
	written := 0
	for _, buf := range bufs {
		if offset < 0 || offset > len(buf) {
			return written, errors.New("invalid WireGuard TUN write offset")
		}
		if err := a.device.WritePacket(a.ctx, buf[offset:]); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

func (a *Adapter) Close() error {
	var err error
	a.once.Do(func() {
		a.cancel()
		select {
		case a.events <- wgtun.EventDown:
		default:
		}
		close(a.events)
		err = a.device.Close()
	})
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
