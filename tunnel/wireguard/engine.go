package wireguard

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/device"
	"virtual-lan/control/protocol"
	"virtual-lan/tunnel"
)

type Engine struct {
	mu      sync.Mutex
	device  *device.Device
	bind    *Bind
	adapter *Adapter
	private *ecdh.PrivateKey
	peers   string
	closed  bool
}

func NewEngine(private *ecdh.PrivateKey, packetDevice tunnel.Device, name string, mtu int, send SendFunc, intercept InterceptFunc, errorf func(string, ...any)) (*Engine, error) {
	if private == nil || packetDevice == nil {
		return nil, errors.New("WireGuard private key and packet device are required")
	}
	if mtu < 576 || mtu > device.MaxContentSize {
		return nil, fmt.Errorf("invalid WireGuard MTU %d", mtu)
	}
	bind := NewBind(256, send)
	adapter := NewAdapter(packetDevice, name, mtu, intercept)
	logger := &device.Logger{Verbosef: device.DiscardLogf, Errorf: errorf}
	if logger.Errorf == nil {
		logger.Errorf = device.DiscardLogf
	}
	wgDevice := device.NewDevice(adapter, bind, logger)
	engine := &Engine{device: wgDevice, bind: bind, adapter: adapter, private: private}
	config := "private_key=" + hex.EncodeToString(private.Bytes()) + "\nlisten_port=0\n\n"
	if err := wgDevice.IpcSet(config); err != nil {
		wgDevice.Close()
		return nil, fmt.Errorf("configure WireGuard identity: %w", err)
	}
	if err := wgDevice.Up(); err != nil {
		wgDevice.Close()
		return nil, fmt.Errorf("start WireGuard device: %w", err)
	}
	return engine, nil
}

func (e *Engine) ConfigurePeers(peers map[string]protocol.Peer) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("WireGuard engine is closed")
	}
	ids := make([]string, 0, len(peers))
	for id := range peers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var config strings.Builder
	config.WriteString("replace_peers=true\n")
	for _, id := range ids {
		peer := peers[id]
		if _, err := e.bind.ParseEndpoint(id); err != nil {
			return fmt.Errorf("invalid WireGuard endpoint for peer %q: %w", id, err)
		}
		publicKey, err := base64.RawStdEncoding.DecodeString(peer.PublicKey)
		if err != nil || len(publicKey) != 32 {
			return fmt.Errorf("invalid WireGuard public key for peer %s", id)
		}
		ip, err := netip.ParseAddr(peer.VirtualIP)
		if err != nil || !ip.Is4() {
			return fmt.Errorf("invalid WireGuard virtual IP for peer %s", id)
		}
		fmt.Fprintf(&config, "public_key=%s\n", hex.EncodeToString(publicKey))
		fmt.Fprintf(&config, "endpoint=%s\n", id)
		config.WriteString("replace_allowed_ips=true\n")
		fmt.Fprintf(&config, "allowed_ip=%s/32\n", ip)
		config.WriteString("persistent_keepalive_interval=25\n")
	}
	config.WriteByte('\n')
	peerConfig := config.String()
	if peerConfig == e.peers {
		return nil
	}
	if err := e.device.IpcSet(peerConfig); err != nil {
		return fmt.Errorf("configure WireGuard peers: %w", err)
	}
	e.peers = peerConfig
	return nil
}

func (e *Engine) Inject(peerID string, datagram []byte) error {
	return e.bind.Inject(peerID, datagram)
}

// WritePlaintext injects an already authenticated broadcast or multicast IP
// packet into the operating-system adapter. Unicast traffic must use Inject.
func (e *Engine) WritePlaintext(ctx context.Context, packet []byte) error {
	e.mu.Lock()
	closed := e.closed
	adapter := e.adapter
	e.mu.Unlock()
	if closed {
		return errors.New("WireGuard engine is closed")
	}
	return adapter.device.WritePacket(ctx, packet)
}

func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	e.device.Close()
	return nil
}
