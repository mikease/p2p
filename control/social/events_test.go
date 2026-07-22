package social

import "testing"

func TestEventHubPublishesOnlyToRecipientsAndKeepsNewest(t *testing.T) {
	hub := NewEventHub()
	alice, cancelAlice := hub.Subscribe("alice")
	defer cancelAlice()
	bob, cancelBob := hub.Subscribe("bob")
	defer cancelBob()
	hub.Publish([]string{"alice"}, Event{ID: "first", Type: "chat_message"})
	if event := <-alice; event.ID != "first" {
		t.Fatalf("unexpected Alice event: %#v", event)
	}
	select {
	case event := <-bob:
		t.Fatalf("Bob received unrelated event: %#v", event)
	default:
	}
	for index := 0; index < 70; index++ {
		hub.Publish([]string{"alice"}, Event{ID: string(rune('a' + index)), Type: "chat_message"})
	}
	newest := Event{}
	for index := 0; index < 64; index++ {
		newest = <-alice
	}
	if newest.ID != string(rune('a'+69)) {
		t.Fatalf("newest buffered event=%q; want last published", newest.ID)
	}
}
