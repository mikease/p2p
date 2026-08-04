package gameprofile

import "testing"

func TestProfileDiscoveryIsRestrictedByDestinationProtocolAndPort(t *testing.T) {
	profiles, err := Parse("minecraft-java,minecraft-bedrock,factorio,source,terraria")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		destination [4]byte
		protocol    byte
		port        uint16
		want        string
	}{
		{"java", [4]byte{224, 0, 2, 60}, 17, 4445, "minecraft-java"},
		{"bedrock", [4]byte{255, 255, 255, 255}, 17, 19132, "minecraft-bedrock"},
		{"factorio", [4]byte{10, 231, 255, 255}, 17, 34197, "factorio"},
		{"source", [4]byte{255, 255, 255, 255}, 17, 27015, "source"},
		{"wrong multicast", [4]byte{224, 0, 2, 61}, 17, 4445, ""},
		{"wrong port", [4]byte{255, 255, 255, 255}, 17, 9999, ""},
		{"tcp discovery", [4]byte{255, 255, 255, 255}, 6, 19132, ""},
	} {
		packet := udpPacket(test.destination, test.protocol, test.port)
		got, ok := MatchDiscovery(profiles, packet)
		if got != test.want || ok != (test.want != "") {
			t.Fatalf("%s got=%q,%v want=%q", test.name, got, ok, test.want)
		}
	}
	malformed := udpPacket([4]byte{255, 255, 255, 255}, 17, 19132)
	malformed[24], malformed[25] = 0, 7
	if profile, ok := MatchDiscovery(profiles, malformed); ok {
		t.Fatalf("accepted invalid UDP length as %q", profile)
	}
}

func TestParseRejectsUnknownProfileAndDeduplicatesRoutes(t *testing.T) {
	if _, err := Parse("minecraft-java,unknown"); err == nil {
		t.Fatal("unknown profile was accepted")
	}
	profiles, err := Parse("minecraft-bedrock,factorio,source")
	if err != nil {
		t.Fatal(err)
	}
	routes := Routes(profiles)
	if len(routes) != 1 || routes[0] != "255.255.255.255/32" {
		t.Fatalf("routes=%v", routes)
	}
}

func udpPacket(destination [4]byte, protocol byte, port uint16) []byte {
	packet := make([]byte, 28)
	packet[0] = 0x45
	packet[2], packet[3] = 0, 28
	packet[9] = protocol
	copy(packet[12:16], []byte{10, 231, 0, 1})
	copy(packet[16:20], destination[:])
	packet[22], packet[23] = byte(port>>8), byte(port)
	packet[24], packet[25] = 0, 8
	return packet
}
