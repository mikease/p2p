//go:build windows

// Package tun integrates the virtual LAN client with an operating-system TUN.
package tun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	wintunRingCapacity  = 0x400000
	errorHandleEOF      = syscall.Errno(38)
	errorBufferOverflow = syscall.Errno(111)
	errorNoMoreItems    = syscall.Errno(259)
	minecraftLANPrefix  = "224.0.2.60/32"
)

type Wintun struct {
	mu           sync.Mutex
	closed       bool
	dll          *syscall.LazyDLL
	adapter      uintptr
	session      uintptr
	readEvent    syscall.Handle
	endSession   *syscall.LazyProc
	closeAdapter *syscall.LazyProc
	receive      *syscall.LazyProc
	release      *syscall.LazyProc
	allocate     *syscall.LazyProc
	send         *syscall.LazyProc
	moveMemory   *syscall.LazyProc
}

// OpenWintun creates a Wintun adapter and starts a packet ring session. The
// caller must use an official signed wintun.dll matching the process architecture.
func OpenWintun(dllPath, adapterName string) (*Wintun, error) {
	if dllPath == "" || adapterName == "" {
		return nil, errors.New("Wintun DLL path and adapter name are required")
	}
	dll := syscall.NewLazyDLL(dllPath)
	open := dll.NewProc("WintunOpenAdapter")
	create := dll.NewProc("WintunCreateAdapter")
	start := dll.NewProc("WintunStartSession")
	getReadEvent := dll.NewProc("WintunGetReadWaitEvent")
	name, err := syscall.UTF16PtrFromString(adapterName)
	if err != nil {
		return nil, err
	}
	tunnelType, _ := syscall.UTF16PtrFromString("VirtualLAN")
	// Reuse our named adapter after an unclean shutdown or a transient Windows
	// device-registration failure. Creating a new random adapter on every retry
	// leaves hidden interfaces behind and can make SetupAPI return DEVICE_NOT_READY.
	adapter, _, _ := open.Call(uintptr(unsafe.Pointer(name)))
	var callErr error
	if adapter == 0 {
		adapter, _, callErr = create.Call(
			uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(tunnelType)), 0,
		)
	}
	if adapter == 0 {
		return nil, fmt.Errorf("create Wintun adapter: %w", usefulCallError(callErr))
	}
	closeAdapter := dll.NewProc("WintunCloseAdapter")
	session, _, callErr := start.Call(adapter, wintunRingCapacity)
	if session == 0 {
		closeAdapter.Call(adapter)
		return nil, fmt.Errorf("start Wintun session: %w", usefulCallError(callErr))
	}
	readEvent, _, callErr := getReadEvent.Call(session)
	if readEvent == 0 {
		dll.NewProc("WintunEndSession").Call(session)
		closeAdapter.Call(adapter)
		return nil, fmt.Errorf("get Wintun read event: %w", usefulCallError(callErr))
	}
	return &Wintun{
		dll: dll, adapter: adapter, session: session, readEvent: syscall.Handle(readEvent),
		endSession: dll.NewProc("WintunEndSession"), closeAdapter: closeAdapter,
		receive: dll.NewProc("WintunReceivePacket"), release: dll.NewProc("WintunReleaseReceivePacket"),
		allocate: dll.NewProc("WintunAllocateSendPacket"), send: dll.NewProc("WintunSendPacket"),
		moveMemory: syscall.NewLazyDLL("ntdll.dll").NewProc("RtlMoveMemory"),
	}, nil
}

func (d *Wintun) ReadPacket(ctx context.Context, dst []byte) (int, error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return 0, io.EOF
		}
		var size uint32
		pointer, _, callErr := d.receive.Call(d.session, uintptr(unsafe.Pointer(&size)))
		if pointer != 0 {
			if int(size) > len(dst) {
				d.release.Call(d.session, pointer)
				d.mu.Unlock()
				return 0, errors.New("Wintun packet exceeds destination buffer")
			}
			d.moveMemory.Call(uintptr(unsafe.Pointer(&dst[0])), pointer, uintptr(size))
			d.release.Call(d.session, pointer)
			d.mu.Unlock()
			return int(size), nil
		}
		d.mu.Unlock()
		err := usefulCallError(callErr)
		if errors.Is(err, errorHandleEOF) {
			return 0, io.EOF
		}
		if !errors.Is(err, errorNoMoreItems) {
			return 0, fmt.Errorf("receive Wintun packet: %w", err)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		default:
		}
		_, _ = syscall.WaitForSingleObject(d.readEvent, uint32((100*time.Millisecond)/time.Millisecond))
	}
}

func (d *Wintun) WritePacket(ctx context.Context, packet []byte) error {
	if len(packet) == 0 || len(packet) > 65535 {
		return errors.New("invalid Wintun packet size")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return io.EOF
	}
	pointer, _, callErr := d.allocate.Call(d.session, uintptr(len(packet)))
	if pointer == 0 {
		err := usefulCallError(callErr)
		if errors.Is(err, errorBufferOverflow) {
			return errors.New("Wintun send ring is full")
		}
		return fmt.Errorf("allocate Wintun packet: %w", err)
	}
	d.moveMemory.Call(pointer, uintptr(unsafe.Pointer(&packet[0])), uintptr(len(packet)))
	d.send.Call(d.session, pointer)
	return nil
}

func (d *Wintun) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	if d.session != 0 {
		d.endSession.Call(d.session)
		d.session = 0
	}
	if d.adapter != 0 {
		d.closeAdapter.Call(d.adapter)
		d.adapter = 0
	}
	return nil
}

// ConfigureIPv4 assigns only the virtual subnet route; it never changes the
// machine's default gateway. Administrator privileges are normally required.
func ConfigureIPv4(ctx context.Context, adapterName string, address netip.Addr, prefix netip.Prefix, mtu int) error {
	if !address.Is4() || !prefix.Addr().Is4() || !prefix.Contains(address) || mtu < 576 || mtu > 65535 {
		return errors.New("invalid Wintun IPv4 configuration")
	}
	mask := net.CIDRMask(prefix.Bits(), 32)
	maskIP := net.IP(mask).String()
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		cmd := exec.CommandContext(ctx, "netsh", "interface", "ipv4", "set", "address",
			"name="+adapterName, "source=static", "address="+address.String(), "mask="+maskIP,
			"gateway=none", "store=active")
		output, err := cmd.CombinedOutput()
		if err == nil || adapterHasIPv4(ctx, adapterName, address) {
			lastErr = nil
			break
		}
		lastErr = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("configure Wintun IPv4 address after retries: %w", lastErr)
	}
	cmd := exec.CommandContext(ctx, "netsh", "interface", "ipv4", "set", "subinterface",
		adapterName, "mtu="+fmt.Sprint(mtu), "store=active")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("configure Wintun MTU: %w: %s", err, string(output))
	}
	return nil
}

// ConfigureMinecraftLANRoute directs Java Edition's LAN announcement group
// into Wintun. The existing encrypted multicast fanout then delivers the
// original IPv4/UDP packet to authorized peers, preserving the host's virtual
// source address so Minecraft can connect to the advertised port directly.
// The route is active-only and is explicitly removed when the app disconnects.
func ConfigureMinecraftLANRoute(ctx context.Context, adapterName string) error {
	adapterName = strings.TrimSpace(adapterName)
	if adapterName == "" {
		return errors.New("Wintun adapter name is required")
	}
	// Remove a stale active route left by an unclean process termination. Ignore
	// its result because the route normally does not exist on first startup.
	cleanup := exec.CommandContext(ctx, "netsh", minecraftRouteArgs("delete", adapterName)...)
	_, _ = cleanup.CombinedOutput()
	cmd := exec.CommandContext(ctx, "netsh", minecraftRouteArgs("add", adapterName)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("configure Minecraft LAN multicast route: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func RemoveMinecraftLANRoute(ctx context.Context, adapterName string) error {
	adapterName = strings.TrimSpace(adapterName)
	if adapterName == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "netsh", minecraftRouteArgs("delete", adapterName)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("remove Minecraft LAN multicast route: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func minecraftRouteArgs(action, adapterName string) []string {
	args := []string{"interface", "ipv4", action, "route", "prefix=" + minecraftLANPrefix, "interface=" + adapterName}
	if action == "add" {
		args = append(args, "nexthop=0.0.0.0", "metric=1")
	}
	return append(args, "store=active")
}

func adapterHasIPv4(ctx context.Context, adapterName string, address netip.Addr) bool {
	cmd := exec.CommandContext(ctx, "netsh", "interface", "ipv4", "show", "addresses", "name="+adapterName)
	output, err := cmd.CombinedOutput()
	return err == nil && adapterOutputHasIPv4(output, address.String())
}

func adapterOutputHasIPv4(output []byte, address string) bool {
	for _, field := range strings.FieldsFunc(string(output), func(value rune) bool {
		return (value < '0' || value > '9') && value != '.'
	}) {
		if field == address {
			return true
		}
	}
	return false
}

func usefulCallError(err error) error {
	if err == nil || errors.Is(err, syscall.Errno(0)) {
		return errors.New("Windows API call failed")
	}
	return err
}
