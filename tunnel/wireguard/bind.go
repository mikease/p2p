package wireguard

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
)

type SendFunc func(peerID string, datagram []byte) error

type inboundDatagram struct {
	peerID string
	data   []byte
}

// Bind connects wireguard-go to virtual-lan's existing path manager. It does
// not open another UDP socket; Send passes WireGuard ciphertext to the direct
// or relay transport selected by the client.
type Bind struct {
	mu      sync.RWMutex
	open    bool
	closed  chan struct{}
	inbound chan inboundDatagram
	send    SendFunc
}

func NewBind(queue int, send SendFunc) *Bind {
	if queue < 1 {
		queue = 1
	}
	return &Bind{inbound: make(chan inboundDatagram, queue), send: send}
}

func (b *Bind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	b.open = true
	b.closed = make(chan struct{})
	closed := b.closed
	return []conn.ReceiveFunc{b.receiveFunc(closed)}, 0, nil
}

func (b *Bind) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open {
		close(b.closed)
		b.open = false
	}
	return nil
}

func (b *Bind) SetMark(mark uint32) error { return nil }
func (b *Bind) BatchSize() int            { return 1 }

func (b *Bind) Send(bufs [][]byte, endpoint conn.Endpoint) error {
	peer, ok := endpoint.(Endpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	if b.send == nil {
		return errors.New("WireGuard bind has no sender")
	}
	for _, buf := range bufs {
		if len(buf) == 0 {
			continue
		}
		if err := b.send(peer.peerID, buf); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bind) ParseEndpoint(value string) (conn.Endpoint, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\x00\r\n") {
		return nil, errors.New("invalid virtual WireGuard endpoint")
	}
	return Endpoint{peerID: value}, nil
}

// Inject delivers a WireGuard datagram received through a direct or relayed
// virtual-lan packet to wireguard-go.
func (b *Bind) Inject(peerID string, datagram []byte) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.open {
		return net.ErrClosed
	}
	copyDatagram := append([]byte(nil), datagram...)
	select {
	case b.inbound <- inboundDatagram{peerID: peerID, data: copyDatagram}:
		return nil
	default:
		return errors.New("WireGuard inbound queue is full")
	}
}

func (b *Bind) receiveFunc(closed <-chan struct{}) conn.ReceiveFunc {
	return func(packets [][]byte, sizes []int, endpoints []conn.Endpoint) (int, error) {
		if len(packets) == 0 || len(sizes) == 0 || len(endpoints) == 0 {
			return 0, errors.New("WireGuard supplied empty receive batch")
		}
		select {
		case <-closed:
			return 0, net.ErrClosed
		case datagram := <-b.inbound:
			if len(datagram.data) > len(packets[0]) {
				return 0, errors.New("WireGuard receive buffer is too small")
			}
			sizes[0] = copy(packets[0], datagram.data)
			endpoints[0] = Endpoint{peerID: datagram.peerID}
			return 1, nil
		}
	}
}

type Endpoint struct {
	peerID string
}

func (e Endpoint) ClearSrc()           {}
func (e Endpoint) SrcToString() string { return "" }
func (e Endpoint) DstToString() string { return e.peerID }
func (e Endpoint) DstToBytes() []byte  { return []byte(e.peerID) }
func (e Endpoint) DstIP() netip.Addr   { return netip.Addr{} }
func (e Endpoint) SrcIP() netip.Addr   { return netip.Addr{} }
