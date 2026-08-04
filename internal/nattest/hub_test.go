package nattest

import (
	"testing"
	"time"

	"virtual-lan/control/protocol"
)

func TestHubRunsDirectAndRelayScenariosForMultipleAgents(t *testing.T) {
	now := time.Unix(1000, 0)
	hub, err := NewHub([]string{"charlie", "alice", "bob"}, []Scenario{
		{Name: ScenarioDirectPreferred, Duration: time.Second, RequireDirect: true},
		{Name: ScenarioRelayOnly, Duration: time.Second, DisableDirect: true},
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	for _, agent := range []string{"alice", "bob", "charlie"} {
		command, err := hub.Update(observation(agent, 0, protocol.PeerPathP2P, now), now)
		if err != nil || command.Generation != 1 || command.Scenario.Name != ScenarioDirectPreferred {
			t.Fatalf("initial command=%#v err=%v", command, err)
		}
	}
	for _, agent := range []string{"alice", "bob", "charlie"} {
		_, _ = hub.Update(observation(agent, 1, protocol.PeerPathP2P, now.Add(100*time.Millisecond)), now.Add(100*time.Millisecond))
	}
	// A heartbeat after the duration closes the first scenario and announces the second.
	command, err := hub.Update(observation("alice", 1, protocol.PeerPathP2P, now.Add(1200*time.Millisecond)), now.Add(1200*time.Millisecond))
	if err != nil || command.Generation != 2 || command.Scenario.Name != ScenarioRelayOnly {
		t.Fatalf("second command=%#v err=%v report=%#v", command, err, hub.Report(now.Add(1200*time.Millisecond)))
	}
	for _, agent := range []string{"alice", "bob", "charlie"} {
		_, _ = hub.Update(observation(agent, 2, protocol.PeerPathQUICRelay, now.Add(1300*time.Millisecond)), now.Add(1300*time.Millisecond))
	}
	command, err = hub.Update(observation("bob", 2, protocol.PeerPathQUICRelay, now.Add(2400*time.Millisecond)), now.Add(2400*time.Millisecond))
	if err != nil || !command.Done {
		t.Fatalf("final command=%#v err=%v", command, err)
	}
	report := hub.Report(now.Add(2400 * time.Millisecond))
	if !report.Done || len(report.Results) != 2 || !report.Results[0].Passed || !report.Results[1].Passed {
		t.Fatalf("report=%#v", report)
	}
}

func TestHubReportsPathFailureWithoutStoppingNextScenario(t *testing.T) {
	now := time.Unix(2000, 0)
	hub, err := NewHub([]string{"alice", "bob"}, []Scenario{{Name: ScenarioDirectPreferred, Duration: time.Second, RequireDirect: true}}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alice", "bob"} {
		_, _ = hub.Update(observation(id, 1, protocol.PeerPathWSSRelay, now), now)
	}
	_, _ = hub.Update(observation("alice", 1, protocol.PeerPathWSSRelay, now.Add(2*time.Second)), now.Add(2*time.Second))
	report := hub.Report(now.Add(2 * time.Second))
	if !report.Done || len(report.Results) != 1 || report.Results[0].Passed {
		t.Fatalf("report=%#v", report)
	}
}

func TestHubRejectsUnknownAgent(t *testing.T) {
	hub, err := NewHub([]string{"alice", "bob"}, []Scenario{{Name: "test", Duration: time.Second}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Update(Observation{AgentID: "mallory"}, time.Now()); err == nil {
		t.Fatal("unknown agent was accepted")
	}
}

func TestHubDoesNotStartScenarioBeforeClientStatusIsReady(t *testing.T) {
	now := time.Unix(3000, 0)
	hub, err := NewHub([]string{"alice", "bob"}, []Scenario{{Name: "test", Duration: time.Second}}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alice", "bob"} {
		_, _ = hub.Update(Observation{AgentID: id, Generation: 1, ClientRunning: true}, now)
	}
	_, _ = hub.Update(Observation{AgentID: "alice", Generation: 1, ClientRunning: true}, now.Add(2*time.Second))
	if report := hub.Report(now.Add(2 * time.Second)); report.Done || len(report.Results) != 0 {
		t.Fatalf("unready clients advanced the scenario: %#v", report)
	}
}

func observation(agent string, generation uint64, path string, now time.Time) Observation {
	nodes := map[string]string{"alice": "node-a", "bob": "node-b", "charlie": "node-c"}
	paths := make(map[string]string)
	peers := make([]protocol.Peer, 0, len(nodes)-1)
	for other, node := range nodes {
		if other == agent {
			continue
		}
		paths[node] = path
		peers = append(peers, protocol.Peer{NodeID: node, VirtualIP: "10.231.0.2", UpdatedAt: now})
	}
	return Observation{
		AgentID: agent, Generation: generation, ClientRunning: true, UpdatedAt: now,
		ClientStatus: protocol.ClientStatus{
			NodeID: nodes[agent], Peers: peers, PeerPaths: paths, Candidates: []protocol.Candidate{{Type: "host", Addr: "192.0.2.1:1234"}},
			MessagesSent: 3, MessagesReceived: 3, UpdatedAt: now,
		},
	}
}
