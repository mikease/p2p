package routing

import (
	"testing"

	"virtual-lan/control/protocol"
)

func TestUnicastBroadcastAndSourceValidation(t *testing.T) {
	table := New()
	peers := []protocol.Peer{
		{NodeID: "alice", VirtualIP: "10.231.0.2"},
		{NodeID: "bob", VirtualIP: "10.231.0.3"},
	}
	if err := table.Update("10.231.0.1", "10.231.0.0/24", peers); err != nil {
		t.Fatal(err)
	}
	unicast := ipv4Packet([4]byte{10, 231, 0, 1}, [4]byte{10, 231, 0, 3})
	targets, err := table.Targets(unicast)
	if err != nil || len(targets) != 1 || targets[0] != "bob" {
		t.Fatalf("unicast targets=%v err=%v", targets, err)
	}
	_, fanout, err := table.FanoutTargets(unicast)
	if err != nil || fanout {
		t.Fatalf("unicast fanout=%v err=%v", fanout, err)
	}
	broadcast := ipv4Packet([4]byte{10, 231, 0, 1}, [4]byte{10, 231, 0, 255})
	targets, err = table.Targets(broadcast)
	if err != nil || len(targets) != 2 || targets[0] != "alice" || targets[1] != "bob" {
		t.Fatalf("broadcast targets=%v err=%v", targets, err)
	}
	_, fanout, err = table.FanoutTargets(broadcast)
	if err != nil || !fanout {
		t.Fatalf("broadcast fanout=%v err=%v", fanout, err)
	}
	inbound := ipv4Packet([4]byte{10, 231, 0, 3}, [4]byte{10, 231, 0, 1})
	if !table.ValidateSource("bob", inbound) || table.ValidateSource("alice", inbound) {
		t.Fatal("source validation did not enforce peer virtual IP")
	}
}

func TestMinecraftLANMulticastFansOutToAuthorizedPeers(t *testing.T) {
	table := New()
	peers := []protocol.Peer{
		{NodeID: "alice", VirtualIP: "10.231.0.2"},
		{NodeID: "bob", VirtualIP: "10.231.0.3"},
	}
	if err := table.Update("10.231.0.1", "10.231.0.0/24", peers); err != nil {
		t.Fatal(err)
	}

	announcement := ipv4Packet([4]byte{10, 231, 0, 1}, [4]byte{224, 0, 2, 60})
	targets, fanout, err := table.FanoutTargets(announcement)
	if err != nil {
		t.Fatal(err)
	}
	if !fanout || len(targets) != 2 || targets[0] != "alice" || targets[1] != "bob" {
		t.Fatalf("Minecraft LAN targets=%v fanout=%v", targets, fanout)
	}

	inbound := ipv4Packet([4]byte{10, 231, 0, 3}, [4]byte{224, 0, 2, 60})
	if !table.ValidateSource("bob", inbound) || table.ValidateSource("alice", inbound) {
		t.Fatal("Minecraft LAN multicast did not preserve authenticated virtual source")
	}
}

func TestRejectsMalformedPacket(t *testing.T) {
	table := New()
	if _, err := table.Targets([]byte{0x40}); err == nil {
		t.Fatal("expected malformed packet to fail")
	}
}

func ipv4Packet(source, destination [4]byte) []byte {
	p := make([]byte, 20)
	p[0] = 0x45
	p[2], p[3] = 0, 20
	copy(p[12:16], source[:])
	copy(p[16:20], destination[:])
	return p
}
