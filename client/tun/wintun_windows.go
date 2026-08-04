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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wintunRingCapacity      = 0x400000
	wintunOpenAttempts      = 8
	wintunOpenRetryDelay    = 250 * time.Millisecond
	wintunRegistrationWait  = 5 * time.Second
	wintunRegistrationPoll  = 100 * time.Millisecond
	wintunAddressReadyWait  = 5 * time.Second
	wintunInterfaceMetric   = 5
	wintunRequestedGUIDText = "{6F0D7D03-CDBF-4F50-B5DF-DFC39E4D2FA3}"
	wintunTunnelDescription = "VirtualLAN Tunnel"
	errorHandleEOF          = syscall.Errno(38)
	errorBufferOverflow     = syscall.Errno(111)
	errorNoMoreItems        = syscall.Errno(259)
	minecraftLANPrefix      = "224.0.2.60/32"
	limitedBroadcastPrefix  = "255.255.255.255/32"
)

var (
	// Keep a deterministic adapter identity like mature LAN-play clients do.
	// Existing adapters are still opened by their stable friendly name first,
	// so this GUID only affects a fresh adapter creation and is upgrade-safe.
	wintunRequestedGUID = windows.GUID{
		Data1: 0x6f0d7d03, Data2: 0xcdbf, Data3: 0x4f50,
		Data4: [8]byte{0xb5, 0xdf, 0xdf, 0xc3, 0x9e, 0x4d, 0x2f, 0xa3},
	}
	ipHelperDLL                         = windows.NewLazySystemDLL("iphlpapi.dll")
	initializeUnicastIPAddressEntryProc = ipHelperDLL.NewProc("InitializeUnicastIpAddressEntry")
	createUnicastIPAddressEntryProc     = ipHelperDLL.NewProc("CreateUnicastIpAddressEntry")
	deleteUnicastIPAddressEntryProc     = ipHelperDLL.NewProc("DeleteUnicastIpAddressEntry")
	initializeIPInterfaceEntryProc      = ipHelperDLL.NewProc("InitializeIpInterfaceEntry")
	getIPInterfaceEntryProc             = ipHelperDLL.NewProc("GetIpInterfaceEntry")
	setIPInterfaceEntryProc             = ipHelperDLL.NewProc("SetIpInterfaceEntry")
)

type wintunAdapterIdentity struct {
	name        string
	description string
	adapterGUID string
	luid        uint64
	index       uint32
	addresses   []wintunIPv4Address
}

type wintunIPv4Address struct {
	address netip.Addr
	prefix  int
}

type Wintun struct {
	mu             sync.Mutex
	closed         bool
	name           string
	interfaceLUID  uint64
	interfaceIndex uint32
	adapterGUID    string
	driverVersion  uint32
	dll            *syscall.LazyDLL
	adapter        uintptr
	session        uintptr
	readEvent      syscall.Handle
	endSession     *syscall.LazyProc
	closeAdapter   *syscall.LazyProc
	receive        *syscall.LazyProc
	release        *syscall.LazyProc
	allocate       *syscall.LazyProc
	send           *syscall.LazyProc
	moveMemory     *syscall.LazyProc
}

type WintunRepairReport struct {
	AdapterName    string `json:"adapter_name"`
	AdapterGUID    string `json:"adapter_guid"`
	InterfaceIndex uint32 `json:"interface_index"`
	DriverVersion  string `json:"driver_version"`
	RemovedIPv4    int    `json:"removed_ipv4"`
	StableIdentity bool   `json:"stable_identity"`
}

// OpenWintun creates a Wintun adapter and starts a packet ring session. The
// caller must use an official signed wintun.dll matching the process architecture.
func OpenWintun(dllPath, adapterName string) (*Wintun, error) {
	dllPath, adapterName = strings.TrimSpace(dllPath), strings.TrimSpace(adapterName)
	if dllPath == "" || adapterName == "" {
		return nil, errors.New("Wintun DLL path and adapter name are required")
	}
	dll := syscall.NewLazyDLL(dllPath)
	open := dll.NewProc("WintunOpenAdapter")
	create := dll.NewProc("WintunCreateAdapter")
	start := dll.NewProc("WintunStartSession")
	getReadEvent := dll.NewProc("WintunGetReadWaitEvent")
	getAdapterLUID := dll.NewProc("WintunGetAdapterLUID")
	getDriverVersion := dll.NewProc("WintunGetRunningDriverVersion")
	name, err := syscall.UTF16PtrFromString(adapterName)
	if err != nil {
		return nil, err
	}
	tunnelType, _ := syscall.UTF16PtrFromString("VirtualLAN")
	closeAdapter := dll.NewProc("WintunCloseAdapter")
	// Reuse the stable named adapter. SetupAPI may publish the adapter slightly
	// after WintunCreateAdapter returns, so retry open/create instead of producing
	// random hidden adapters after a transient DEVICE_NOT_READY/ALREADY_EXISTS.
	adapter, err := openOrCreateWintunAdapter(open, create, name, tunnelType, &wintunRequestedGUID)
	if err != nil {
		return nil, err
	}
	var interfaceLUID uint64
	getAdapterLUID.Call(adapter, uintptr(unsafe.Pointer(&interfaceLUID)))
	if interfaceLUID == 0 {
		closeAdapter.Call(adapter)
		return nil, errors.New("get Wintun adapter LUID: Windows API returned an empty identifier")
	}
	registrationContext, cancelRegistration := context.WithTimeout(context.Background(), wintunRegistrationWait)
	identity, err := waitForWintunAdapter(registrationContext, interfaceLUID)
	cancelRegistration()
	if err != nil {
		closeAdapter.Call(adapter)
		return nil, fmt.Errorf("wait for Wintun adapter registration: %w", err)
	}
	driverVersion, _, callErr := getDriverVersion.Call()
	if driverVersion == 0 {
		closeAdapter.Call(adapter)
		return nil, fmt.Errorf("read Wintun driver version: %w", usefulCallError(callErr))
	}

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
		name: adapterName, interfaceLUID: identity.luid, interfaceIndex: identity.index, adapterGUID: identity.adapterGUID, driverVersion: uint32(driverVersion),
		dll: dll, adapter: adapter, session: session, readEvent: syscall.Handle(readEvent),
		endSession: dll.NewProc("WintunEndSession"), closeAdapter: closeAdapter,
		receive: dll.NewProc("WintunReceivePacket"), release: dll.NewProc("WintunReleaseReceivePacket"),
		allocate: dll.NewProc("WintunAllocateSendPacket"), send: dll.NewProc("WintunSendPacket"),
		moveMemory: syscall.NewLazyDLL("ntdll.dll").NewProc("RtlMoveMemory"),
	}, nil
}

func openOrCreateWintunAdapter(open, create *syscall.LazyProc, name, tunnelType *uint16, requestedGUID *windows.GUID) (uintptr, error) {
	var lastErr error
	for attempt := 0; attempt < wintunOpenAttempts; attempt++ {
		adapter, _, _ := open.Call(uintptr(unsafe.Pointer(name)))
		if adapter != 0 {
			return adapter, nil
		}
		adapter, _, callErr := create.Call(
			uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(tunnelType)), uintptr(unsafe.Pointer(requestedGUID)),
		)
		if adapter != 0 {
			return adapter, nil
		}
		lastErr = usefulCallError(callErr)
		if attempt+1 < wintunOpenAttempts {
			time.Sleep(wintunOpenRetryDelay)
		}
	}
	return 0, fmt.Errorf("open or create Wintun adapter after %d attempts: %w", wintunOpenAttempts, lastErr)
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
		return normalizeWintunSendAllocationError(callErr)
	}
	d.moveMemory.Call(pointer, uintptr(unsafe.Pointer(&packet[0])), uintptr(len(packet)))
	d.send.Call(d.session, pointer)
	return nil
}

func normalizeWintunSendAllocationError(callErr error) error {
	err := usefulCallError(callErr)
	if errors.Is(err, errorBufferOverflow) {
		// Wintun's official example treats a full ring as transient packet
		// loss. Returning a fatal write error here can unnecessarily bring
		// down wireguard-go during a short traffic burst.
		return nil
	}
	return fmt.Errorf("allocate Wintun packet: %w", err)
}

func (d *Wintun) InterfaceIndex() uint32 {
	if d == nil {
		return 0
	}
	return d.interfaceIndex
}

func (d *Wintun) DriverVersion() string {
	if d == nil || d.driverVersion == 0 {
		return "unknown"
	}
	return fmt.Sprintf("%d.%d", d.driverVersion>>16, d.driverVersion&0xffff)
}

// RepairWintun performs the same safe lifecycle used by mature LAN-play
// clients: open or create the owned adapter, prove that a packet session can
// start, clear stale addresses/routes, and close it cleanly. It deliberately
// does not uninstall the shared Wintun driver or touch other adapters.
func RepairWintun(ctx context.Context, dllPath, adapterName string) (WintunRepairReport, error) {
	device, err := OpenWintun(dllPath, adapterName)
	if err != nil {
		return WintunRepairReport{}, err
	}
	report := WintunRepairReport{
		AdapterName: adapterName, AdapterGUID: device.adapterGUID,
		InterfaceIndex: device.InterfaceIndex(), DriverVersion: device.DriverVersion(),
		StableIdentity: strings.EqualFold(device.adapterGUID, wintunRequestedGUIDText),
	}
	removed, resetErr := device.resetConfiguration(ctx)
	report.RemovedIPv4 = removed
	closeErr := device.Close()
	if resetErr != nil {
		return report, resetErr
	}
	if closeErr != nil {
		return report, fmt.Errorf("close repaired Wintun adapter: %w", closeErr)
	}
	return report, nil
}

func (d *Wintun) resetConfiguration(ctx context.Context) (int, error) {
	registrationContext, cancel := context.WithTimeout(ctx, wintunRegistrationWait)
	identity, err := waitForWintunAdapter(registrationContext, d.interfaceLUID)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("resolve Wintun adapter for repair: %w", err)
	}
	if !isOwnedWintunIdentity(identity) {
		return 0, fmt.Errorf("refusing to repair non-Wintun adapter %q (%s)", identity.name, identity.description)
	}
	removed := 0
	for _, existing := range identity.addresses {
		row := newIPv4UnicastRow(identity, existing.address, existing.prefix)
		if err := callIPHelperStatus(deleteUnicastIPAddressEntryProc, uintptr(unsafe.Pointer(&row))); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return removed, fmt.Errorf("remove stale Wintun IPv4 address %s/%d: %w", existing.address, existing.prefix, err)
		}
		removed++
	}
	// A missing route is the normal case and is therefore not a repair failure.
	_ = RemoveGameRoutes(ctx, identity.name, []string{minecraftLANPrefix, limitedBroadcastPrefix})
	return removed, nil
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

// ConfigureIPv4 configures a named Wintun adapter. New callers should prefer
// (*Wintun).ConfigureIPv4 so the exact adapter LUID returned by Wintun is used.
func ConfigureIPv4(ctx context.Context, adapterName string, address netip.Addr, prefix netip.Prefix, mtu int) error {
	if err := validateIPv4Configuration(address, prefix, mtu); err != nil {
		return err
	}
	registrationContext, cancel := context.WithTimeout(ctx, wintunRegistrationWait)
	identity, err := waitForNamedWintunAdapter(registrationContext, strings.TrimSpace(adapterName))
	cancel()
	if err != nil {
		return fmt.Errorf("resolve Wintun adapter %q: %w", adapterName, err)
	}
	return configureIPv4(ctx, identity, address, prefix, mtu)
}

// ConfigureIPv4 assigns only the virtual subnet route to this exact Wintun
// adapter. It never changes the machine's default gateway.
func (d *Wintun) ConfigureIPv4(ctx context.Context, address netip.Addr, prefix netip.Prefix, mtu int) error {
	if d == nil {
		return errors.New("Wintun adapter is nil")
	}
	if err := validateIPv4Configuration(address, prefix, mtu); err != nil {
		return err
	}
	registrationContext, cancel := context.WithTimeout(ctx, wintunRegistrationWait)
	identity, err := waitForWintunAdapter(registrationContext, d.interfaceLUID)
	cancel()
	if err != nil {
		return fmt.Errorf("resolve Wintun adapter LUID %d: %w", d.interfaceLUID, err)
	}
	return configureIPv4(ctx, identity, address, prefix, mtu)
}

func validateIPv4Configuration(address netip.Addr, prefix netip.Prefix, mtu int) error {
	if !address.Is4() || !prefix.Addr().Is4() || !prefix.Contains(address) || mtu < 576 || mtu > 65535 {
		return errors.New("invalid Wintun IPv4 configuration")
	}
	return nil
}

func configureIPv4(ctx context.Context, identity wintunAdapterIdentity, address netip.Addr, prefix netip.Prefix, mtu int) error {
	helperErr := configureIPv4WithIPHelper(ctx, identity, address, prefix, mtu)
	if helperErr == nil {
		return nil
	}
	// IP Helper is the primary path because it identifies the adapter by LUID
	// and is independent of localized command output. Keep the proven netsh path
	// as a recovery option for unusual Windows networking stacks.
	interfaceReference := identity.name
	if identity.index != 0 {
		interfaceReference = strconv.FormatUint(uint64(identity.index), 10)
	}
	if fallbackErr := configureIPv4WithNetsh(ctx, interfaceReference, address, prefix, mtu); fallbackErr != nil {
		return fmt.Errorf("IP Helper configuration failed: %v; netsh fallback failed: %w", helperErr, fallbackErr)
	}
	return nil
}

func configureIPv4WithIPHelper(ctx context.Context, identity wintunAdapterIdentity, address netip.Addr, prefix netip.Prefix, mtu int) error {
	if identity.luid == 0 || identity.index == 0 {
		return errors.New("Wintun adapter identity is incomplete")
	}
	if !isOwnedWintunIdentity(identity) {
		return fmt.Errorf("refusing to configure non-Wintun adapter %q (%s)", identity.name, identity.description)
	}
	desiredExists := false
	for _, existing := range identity.addresses {
		if existing.address == address && existing.prefix == prefix.Bits() {
			desiredExists = true
			continue
		}
		row := newIPv4UnicastRow(identity, existing.address, existing.prefix)
		if err := callIPHelperStatus(deleteUnicastIPAddressEntryProc, uintptr(unsafe.Pointer(&row))); err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) {
			return fmt.Errorf("remove stale Wintun IPv4 address %s/%d: %w", existing.address, existing.prefix, err)
		}
	}
	if !desiredExists {
		row := newIPv4UnicastRow(identity, address, prefix.Bits())
		if err := callIPHelperStatus(createUnicastIPAddressEntryProc, uintptr(unsafe.Pointer(&row))); err != nil {
			if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) && !errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
				return fmt.Errorf("create Wintun IPv4 address %s: %w", prefix, err)
			}
			if readyErr := waitForIPv4Ready(ctx, identity, address, prefix.Bits()); readyErr != nil {
				return fmt.Errorf("virtual address %s already exists outside this Wintun adapter: %w", address, readyErr)
			}
		}
	}
	if err := setWintunMTU(identity, mtu); err != nil {
		return err
	}
	if err := waitForIPv4Ready(ctx, identity, address, prefix.Bits()); err != nil {
		return fmt.Errorf("wait for Wintun IPv4 address %s: %w", address, err)
	}
	return nil
}

func newIPv4UnicastRow(identity wintunAdapterIdentity, address netip.Addr, prefixBits int) windows.MibUnicastIpAddressRow {
	var row windows.MibUnicastIpAddressRow
	initializeUnicastIPAddressEntryProc.Call(uintptr(unsafe.Pointer(&row)))
	row.InterfaceLuid = identity.luid
	row.InterfaceIndex = identity.index
	sockaddr := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.Address))
	sockaddr.Family = windows.AF_INET
	sockaddr.Addr = address.As4()
	row.PrefixOrigin = windows.IpPrefixOriginManual
	row.SuffixOrigin = windows.IpSuffixOriginManual
	row.ValidLifetime = ^uint32(0)
	row.PreferredLifetime = ^uint32(0)
	row.OnLinkPrefixLength = uint8(prefixBits)
	row.SkipAsSource = 0
	return row
}

func setWintunMTU(identity wintunAdapterIdentity, mtu int) error {
	var row windows.MibIpInterfaceRow
	initializeIPInterfaceEntryProc.Call(uintptr(unsafe.Pointer(&row)))
	row.Family = windows.AF_INET
	row.InterfaceLuid = identity.luid
	row.InterfaceIndex = identity.index
	if err := callIPHelperStatus(getIPInterfaceEntryProc, uintptr(unsafe.Pointer(&row))); err != nil {
		return fmt.Errorf("read Wintun IPv4 interface settings: %w", err)
	}
	applyWintunInterfacePolicy(&row, mtu)
	if err := callIPHelperStatus(setIPInterfaceEntryProc, uintptr(unsafe.Pointer(&row))); err != nil {
		return fmt.Errorf("set Wintun MTU to %d: %w", mtu, err)
	}
	return nil
}

func applyWintunInterfacePolicy(row *windows.MibIpInterfaceRow, mtu int) {
	row.NlMtu = uint32(mtu)
	row.UseAutomaticMetric = 0
	row.Metric = wintunInterfaceMetric
	// This adapter owns only the explicitly assigned virtual subnet and host
	// routes. Never let Windows learn or install a default route through it.
	row.DisableDefaultRoutes = 1
}

func waitForIPv4Ready(ctx context.Context, identity wintunAdapterIdentity, address netip.Addr, prefixBits int) error {
	readyContext, cancel := context.WithTimeout(ctx, wintunAddressReadyWait)
	defer cancel()
	for {
		row := newIPv4UnicastRow(identity, address, prefixBits)
		err := windows.GetUnicastIpAddressEntry(&row)
		if err == nil {
			switch row.DadState {
			case windows.IpDadStatePreferred, windows.IpDadStateDeprecated:
				return nil
			case windows.IpDadStateDuplicate:
				return errors.New("Windows duplicate-address detection rejected the virtual IPv4 address")
			}
		}
		select {
		case <-readyContext.Done():
			if err != nil {
				return fmt.Errorf("%w (last Windows error: %v)", readyContext.Err(), err)
			}
			return readyContext.Err()
		case <-time.After(wintunRegistrationPoll):
		}
	}
}

func callIPHelperStatus(proc *windows.LazyProc, args ...uintptr) error {
	status, _, _ := proc.Call(args...)
	if status == 0 {
		return nil
	}
	return syscall.Errno(status)
}

func configureIPv4WithNetsh(ctx context.Context, interfaceReference string, address netip.Addr, prefix netip.Prefix, mtu int) error {
	mask := net.CIDRMask(prefix.Bits(), 32)
	maskIP := net.IP(mask).String()
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		cmd := exec.CommandContext(ctx, "netsh", "interface", "ipv4", "set", "address",
			"name="+interfaceReference, "source=static", "address="+address.String(), "mask="+maskIP,
			"gateway=none", "store=active")
		output, err := cmd.CombinedOutput()
		if err == nil || adapterHasIPv4(ctx, interfaceReference, address) {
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
		interfaceReference, "mtu="+fmt.Sprint(mtu), "store=active")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("configure Wintun MTU: %w: %s", err, string(output))
	}
	return nil
}

func waitForWintunAdapter(ctx context.Context, luid uint64) (wintunAdapterIdentity, error) {
	return waitForAdapter(ctx, func(adapter *windows.IpAdapterAddresses) bool { return adapter.Luid == luid })
}

func waitForNamedWintunAdapter(ctx context.Context, name string) (wintunAdapterIdentity, error) {
	if name == "" {
		return wintunAdapterIdentity{}, errors.New("Wintun adapter name is required")
	}
	return waitForAdapter(ctx, func(adapter *windows.IpAdapterAddresses) bool {
		return windows.UTF16PtrToString(adapter.FriendlyName) == name &&
			isWintunDescription(windows.UTF16PtrToString(adapter.Description))
	})
}

func isOwnedWintunIdentity(identity wintunAdapterIdentity) bool {
	if identity.luid == 0 || identity.index == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(identity.adapterGUID), wintunRequestedGUIDText) || isWintunDescription(identity.description)
}

func isWintunDescription(description string) bool {
	description = strings.TrimSpace(description)
	return strings.EqualFold(description, wintunTunnelDescription) || strings.Contains(strings.ToLower(description), "wintun")
}

func waitForAdapter(ctx context.Context, matches func(*windows.IpAdapterAddresses) bool) (wintunAdapterIdentity, error) {
	for {
		identity, found, err := findAdapter(matches)
		if err == nil && found {
			return identity, nil
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return wintunAdapterIdentity{}, fmt.Errorf("%w (last Windows error: %v)", ctx.Err(), err)
			}
			return wintunAdapterIdentity{}, ctx.Err()
		case <-time.After(wintunRegistrationPoll):
		}
	}
}

func findAdapter(matches func(*windows.IpAdapterAddresses) bool) (wintunAdapterIdentity, bool, error) {
	size := uint32(15 * 1024)
	for attempt := 0; attempt < 3; attempt++ {
		buffer := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		err := windows.GetAdaptersAddresses(
			windows.AF_UNSPEC,
			windows.GAA_FLAG_INCLUDE_ALL_INTERFACES|windows.GAA_FLAG_INCLUDE_PREFIX,
			0,
			first,
			&size,
		)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		if err != nil {
			return wintunAdapterIdentity{}, false, err
		}
		for adapter := first; adapter != nil; adapter = adapter.Next {
			if !matches(adapter) {
				continue
			}
			identity := wintunAdapterIdentity{
				name:        windows.UTF16PtrToString(adapter.FriendlyName),
				description: windows.UTF16PtrToString(adapter.Description),
				adapterGUID: windows.BytePtrToString(adapter.AdapterName),
				luid:        adapter.Luid,
				index:       adapter.IfIndex,
			}
			for unicast := adapter.FirstUnicastAddress; unicast != nil; unicast = unicast.Next {
				ip := unicast.Address.IP().To4()
				if ip == nil {
					continue
				}
				var bytes [4]byte
				copy(bytes[:], ip)
				identity.addresses = append(identity.addresses, wintunIPv4Address{
					address: netip.AddrFrom4(bytes),
					prefix:  int(unicast.OnLinkPrefixLength),
				})
			}
			return identity, true, nil
		}
		return wintunAdapterIdentity{}, false, nil
	}
	return wintunAdapterIdentity{}, false, windows.ERROR_BUFFER_OVERFLOW
}

// ConfigureMinecraftLANRoute directs Java Edition's LAN announcement group
// into Wintun. The existing encrypted multicast fanout then delivers the
// original IPv4/UDP packet to authorized peers, preserving the host's virtual
// source address so Minecraft can connect to the advertised port directly.
// The route is active-only and is explicitly removed when the app disconnects.
func ConfigureMinecraftLANRoute(ctx context.Context, adapterName string) error {
	return ConfigureGameRoutes(ctx, adapterName, []string{minecraftLANPrefix})
}

func RemoveMinecraftLANRoute(ctx context.Context, adapterName string) error {
	return RemoveGameRoutes(ctx, adapterName, []string{minecraftLANPrefix})
}

// ConfigureGameRoutes installs active-only host routes for the exact multicast
// and limited-broadcast destinations declared by enabled game profiles.
func ConfigureGameRoutes(ctx context.Context, adapterName string, prefixes []string) error {
	adapterName = strings.TrimSpace(adapterName)
	if adapterName == "" {
		return errors.New("Wintun adapter name is required")
	}
	configured := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		if err := validateGameRoute(prefix); err != nil {
			removeConfiguredGameRoutes(adapterName, configured)
			return err
		}
		cleanup := exec.CommandContext(ctx, "netsh", gameRouteArgs("delete", adapterName, prefix)...)
		_, _ = cleanup.CombinedOutput()
		cmd := exec.CommandContext(ctx, "netsh", gameRouteArgs("add", adapterName, prefix)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			removeConfiguredGameRoutes(adapterName, configured)
			return fmt.Errorf("configure game discovery route %s: %w: %s", prefix, err, strings.TrimSpace(string(output)))
		}
		configured = append(configured, prefix)
	}
	return nil
}

func removeConfiguredGameRoutes(adapterName string, prefixes []string) {
	cleanupContext, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = RemoveGameRoutes(cleanupContext, adapterName, prefixes)
}

func minecraftRouteArgs(action, adapterName string) []string {
	return gameRouteArgs(action, adapterName, minecraftLANPrefix)
}

func RemoveGameRoutes(ctx context.Context, adapterName string, prefixes []string) error {
	adapterName = strings.TrimSpace(adapterName)
	if adapterName == "" {
		return nil
	}
	var failures []error
	for _, prefix := range prefixes {
		if err := validateGameRoute(prefix); err != nil {
			failures = append(failures, err)
			continue
		}
		cmd := exec.CommandContext(ctx, "netsh", gameRouteArgs("delete", adapterName, prefix)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			failures = append(failures, fmt.Errorf("remove game discovery route %s: %w: %s", prefix, err, strings.TrimSpace(string(output))))
		}
	}
	return errors.Join(failures...)
}

func validateGameRoute(value string) error {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 32 {
		return fmt.Errorf("game discovery route must be an IPv4 /32: %q", value)
	}
	if !prefix.Addr().IsMulticast() && prefix.Addr() != netip.MustParseAddr("255.255.255.255") {
		return fmt.Errorf("game discovery route is not a multicast or limited-broadcast address: %q", value)
	}
	return nil
}

func gameRouteArgs(action, adapterName, prefix string) []string {
	args := []string{"interface", "ipv4", action, "route", "prefix=" + prefix, "interface=" + adapterName}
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
