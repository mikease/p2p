package packet

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	legacyMagic = "VLAN1"
	magic       = "VLAN2"

	TypePunch         = "punch"
	TypePunchAck      = "punch_ack"
	TypeData          = "data"
	TypeIP            = "ip"
	TypeWireGuard     = "wireguard"
	TypeRelayRegister = "relay_register"
	TypeRelayReady    = "relay_ready"
	TypeRelayData     = "relay_data"
)

// Packet is the small discovery and relay envelope used by the transport.
// Payload bytes are encoded without base64 expansion; encryption belongs to
// the tunnel layer.
type Packet struct {
	Type    string `json:"type"`
	Room    string `json:"room"`
	Source  string `json:"source"`
	Target  string `json:"target,omitempty"`
	Token   string `json:"token,omitempty"`
	Payload []byte `json:"payload,omitempty"`
}

func Encode(p Packet) ([]byte, error) {
	if err := validate(p); err != nil {
		return nil, err
	}
	if len(p.Type) > 255 || len(p.Room) > 65535 || len(p.Source) > 65535 || len(p.Target) > 65535 || len(p.Token) > 65535 {
		return nil, errors.New("packet metadata is too large")
	}
	const lengthsSize = 1 + 2 + 2 + 2 + 2 + 4
	metadataSize := len(p.Type) + len(p.Room) + len(p.Source) + len(p.Target) + len(p.Token)
	out := make([]byte, len(magic)+lengthsSize+metadataSize+len(p.Payload))
	copy(out, magic)
	offset := len(magic)
	out[offset] = byte(len(p.Type))
	offset++
	for _, size := range []int{len(p.Room), len(p.Source), len(p.Target), len(p.Token)} {
		binary.BigEndian.PutUint16(out[offset:], uint16(size))
		offset += 2
	}
	binary.BigEndian.PutUint32(out[offset:], uint32(len(p.Payload)))
	offset += 4
	for _, value := range []string{p.Type, p.Room, p.Source, p.Target, p.Token} {
		offset += copy(out[offset:], value)
	}
	copy(out[offset:], p.Payload)
	return out, nil
}

func Decode(b []byte) (Packet, error) {
	if len(b) >= len(legacyMagic) && string(b[:len(legacyMagic)]) == string(legacyMagic) {
		return decodeLegacy(b[len(legacyMagic):])
	}
	const headerSize = 5 + 1 + 2 + 2 + 2 + 2 + 4
	if len(b) < headerSize || string(b[:len(magic)]) != string(magic) {
		return Packet{}, errors.New("invalid virtual-lan packet")
	}
	offset := len(magic)
	typeLength := int(b[offset])
	offset++
	lengths := make([]int, 4)
	for index := range lengths {
		lengths[index] = int(binary.BigEndian.Uint16(b[offset:]))
		offset += 2
	}
	payloadLength := uint64(binary.BigEndian.Uint32(b[offset:]))
	offset += 4
	total := uint64(offset+typeLength) + payloadLength
	for _, size := range lengths {
		total += uint64(size)
	}
	if total != uint64(len(b)) {
		return Packet{}, errors.New("invalid virtual-lan packet lengths")
	}
	readString := func(size int) string {
		value := string(b[offset : offset+size])
		offset += size
		return value
	}
	p := Packet{
		Type: readString(typeLength), Room: readString(lengths[0]),
		Source: readString(lengths[1]), Target: readString(lengths[2]),
		Token: readString(lengths[3]),
	}
	p.Payload = append([]byte(nil), b[offset:]...)
	if err := validate(p); err != nil {
		return Packet{}, err
	}
	return p, nil
}

func decodeLegacy(body []byte) (Packet, error) {
	var p Packet
	if err := json.Unmarshal(body, &p); err != nil {
		return Packet{}, err
	}
	if err := validate(p); err != nil {
		return Packet{}, err
	}
	return p, nil
}

func validate(p Packet) error {
	if p.Type == "" || p.Room == "" || p.Source == "" {
		return errors.New("packet is missing required fields")
	}
	if uint64(len(p.Payload)) > uint64(^uint32(0)) {
		return fmt.Errorf("packet payload is too large: %d", len(p.Payload))
	}
	return nil
}
