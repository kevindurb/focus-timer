package sessions

import (
	"testing"
)

func TestHubDeliversPerAccount(t *testing.T) {
	hub := NewHub()
	alice, cancelAlice := hub.Subscribe(1)
	defer cancelAlice()
	bob, cancelBob := hub.Subscribe(2)
	defer cancelBob()

	hub.Publish(1, Event{Type: "session.started", ServerNow: 10})
	select {
	case ev := <-alice:
		if ev.Type != "session.started" || ev.ServerNow != 10 {
			t.Fatalf("alice event = %+v", ev)
		}
	default:
		t.Fatal("alice did not receive event")
	}
	select {
	case ev := <-bob:
		t.Fatalf("bob received another account's event: %+v", ev)
	default:
	}
}

func TestHubDropsSlowClient(t *testing.T) {
	hub := NewHub()
	slow, _ := hub.Subscribe(1)
	if hub.SubscriberCount(1) != 1 {
		t.Fatal("subscriber not registered")
	}
	for i := 0; i < subscriberBuffer; i++ {
		hub.Publish(1, Event{Type: "fill"})
	}
	hub.Publish(1, Event{Type: "overflow"})

	count := 0
	for range slow {
		count++
	}
	if count != subscriberBuffer {
		t.Fatalf("buffered events = %d, want %d before drop", count, subscriberBuffer)
	}
	if hub.SubscriberCount(1) != 0 {
		t.Fatal("slow client was not dropped")
	}
}

func TestHubUnsubscribeAndShutdown(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.Subscribe(1)
	cancel()
	cancel()
	hub.Publish(1, Event{Type: "ignored"})
	if _, ok := <-ch; ok {
		t.Fatal("channel still open after unsubscribe")
	}

	ch2, _ := hub.Subscribe(2)
	hub.Shutdown()
	if _, ok := <-ch2; ok {
		t.Fatal("channel still open after shutdown")
	}
	if hub.SubscriberCount(2) != 0 {
		t.Fatal("subscribers left after shutdown")
	}
	ch3, _ := hub.Subscribe(3)
	if _, ok := <-ch3; ok {
		t.Fatal("subscribe after shutdown returned an open channel")
	}
}
