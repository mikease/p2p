package stun

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
)

const (
	bindingRequest  = 0x0001
	bindingResponse = 0x0101
	magicCookie     = 0x2112A442
	attrXORMapped   = 0x0020
)

// NewBindingRequest builds an RFC 8489 STUN Binding request.
func NewBindingRequest() ([]byte, [12]byte, error) {
	var tx [12]byte
	if _, err := rand.Read(tx[:]); err != nil {
		return nil, tx, err
	}
	b := make([]byte, 20)
	binary.BigEndian.PutUint16(b[0:2], bindingRequest)
	binary.BigEndian.PutUint32(b[4:8], magicCookie)
	copy(b[8:20], tx[:])
	return b, tx, nil
}

func IsBindingRequest(b []byte) bool {
	return len(b) >= 20 && binary.BigEndian.Uint16(b[0:2]) == bindingRequest && binary.BigEndian.Uint32(b[4:8]) == magicCookie
}

// BindingResponse returns a minimal XOR-MAPPED-ADDRESS response.
func BindingResponse(request []byte, observed netip.AddrPort) ([]byte, error) {
	if !IsBindingRequest(request) {
		return nil, errors.New("not a binding request")
	}
	ip := observed.Addr().Unmap()
	family := byte(0x01)
	ipBytes := ip.AsSlice()
	if ip.Is6() {
		family = 0x02
	}
	attrLen := 4 + len(ipBytes)
	resp := make([]byte, 20+4+attrLen)
	binary.BigEndian.PutUint16(resp[0:2], bindingResponse)
	binary.BigEndian.PutUint16(resp[2:4], uint16(4+attrLen))
	binary.BigEndian.PutUint32(resp[4:8], magicCookie)
	copy(resp[8:20], request[8:20])
	binary.BigEndian.PutUint16(resp[20:22], attrXORMapped)
	binary.BigEndian.PutUint16(resp[22:24], uint16(attrLen))
	resp[25] = family
	binary.BigEndian.PutUint16(resp[26:28], observed.Port()^uint16(magicCookie>>16))
	mask := make([]byte, len(ipBytes))
	binary.BigEndian.PutUint32(mask[:4], magicCookie)
	if ip.Is6() {
		copy(mask[4:], request[8:20])
	}
	for i := range ipBytes {
		resp[28+i] = ipBytes[i] ^ mask[i]
	}
	return resp, nil
}

// ParseBindingResponse validates a response transaction and extracts the
// server-reflexive address from XOR-MAPPED-ADDRESS.
func ParseBindingResponse(b []byte, tx [12]byte) (netip.AddrPort, error) {
	if len(b) < 20 || binary.BigEndian.Uint16(b[0:2]) != bindingResponse || binary.BigEndian.Uint32(b[4:8]) != magicCookie {
		return netip.AddrPort{}, errors.New("invalid binding response")
	}
	if string(b[8:20]) != string(tx[:]) {
		return netip.AddrPort{}, errors.New("transaction ID mismatch")
	}
	end := 20 + int(binary.BigEndian.Uint16(b[2:4]))
	if end > len(b) {
		return netip.AddrPort{}, errors.New("truncated binding response")
	}
	for off := 20; off+4 <= end; {
		typ := binary.BigEndian.Uint16(b[off : off+2])
		length := int(binary.BigEndian.Uint16(b[off+2 : off+4]))
		start := off + 4
		if start+length > end {
			return netip.AddrPort{}, errors.New("truncated STUN attribute")
		}
		if typ == attrXORMapped {
			return parseXORMapped(b[start:start+length], tx)
		}
		off = start + ((length + 3) &^ 3)
	}
	return netip.AddrPort{}, errors.New("XOR-MAPPED-ADDRESS not found")
}

// BindingResponseTransaction returns the transaction ID for a syntactically
// recognizable STUN binding response. A shared UDP socket can use this to
// dispatch asynchronous refresh replies before attempting to decode Virtual
// LAN transport packets.
func BindingResponseTransaction(b []byte) ([12]byte, bool) {
	var tx [12]byte
	if len(b) < 20 || binary.BigEndian.Uint16(b[0:2]) != bindingResponse || binary.BigEndian.Uint32(b[4:8]) != magicCookie {
		return tx, false
	}
	copy(tx[:], b[8:20])
	return tx, true
}

func parseXORMapped(v []byte, tx [12]byte) (netip.AddrPort, error) {
	if len(v) < 8 {
		return netip.AddrPort{}, errors.New("short XOR-MAPPED-ADDRESS")
	}
	port := binary.BigEndian.Uint16(v[2:4]) ^ uint16(magicCookie>>16)
	var raw []byte
	var mask []byte
	switch v[1] {
	case 0x01:
		raw = append([]byte(nil), v[4:8]...)
		mask = make([]byte, 4)
		binary.BigEndian.PutUint32(mask, magicCookie)
	case 0x02:
		if len(v) < 20 {
			return netip.AddrPort{}, errors.New("short IPv6 XOR-MAPPED-ADDRESS")
		}
		raw = append([]byte(nil), v[4:20]...)
		mask = make([]byte, 16)
		binary.BigEndian.PutUint32(mask[:4], magicCookie)
		copy(mask[4:], tx[:])
	default:
		return netip.AddrPort{}, fmt.Errorf("unknown address family %d", v[1])
	}
	for i := range raw {
		raw[i] ^= mask[i]
	}
	ip, ok := netip.AddrFromSlice(raw)
	if !ok {
		return netip.AddrPort{}, errors.New("invalid mapped address")
	}
	return netip.AddrPortFrom(ip.Unmap(), port), nil
}

func AddrPortFromUDP(addr *net.UDPAddr) (netip.AddrPort, bool) {
	ip, ok := netip.AddrFromSlice(addr.IP)
	if !ok || addr.Port < 0 || addr.Port > 65535 {
		return netip.AddrPort{}, false
	}
	ip = ip.Unmap()
	if addr.Zone != "" && ip.Is6() {
		ip = ip.WithZone(addr.Zone)
	}
	return netip.AddrPortFrom(ip, uint16(addr.Port)), true
}
