package sessions

import "sync"

// Hub fans events out to every connected device of one account. Publishing is
// non-blocking: a client that cannot keep up is dropped and resynchronizes from
// the snapshot on its next connection.
type Hub struct {
	mu   sync.Mutex
	subs map[int64]map[chan Event]struct{}
	done bool
}

// NewHub creates an empty hub.
func NewHub() *Hub {
	return &Hub{subs: make(map[int64]map[chan Event]struct{})}
}

const subscriberBuffer = 16

// Subscribe registers a device and returns its event channel plus an
// unsubscribe function. The channel is closed when the subscriber is dropped or
// the hub shuts down.
func (h *Hub) Subscribe(userID int64) (<-chan Event, func()) {
	ch := make(chan Event, subscriberBuffer)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		close(ch)
		return ch, func() {}
	}
	if h.subs[userID] == nil {
		h.subs[userID] = make(map[chan Event]struct{})
	}
	h.subs[userID][ch] = struct{}{}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.removeLocked(userID, ch) {
				close(ch)
			}
		})
	}
	return ch, cancel
}

// Publish delivers an event to every subscriber of userID, dropping clients
// whose buffers are full or already closed.
func (h *Hub) Publish(userID int64, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[userID] {
		select {
		case ch <- ev:
		default:
			if h.removeLocked(userID, ch) {
				close(ch)
			}
		}
	}
}

// SubscriberCount reports connected devices for an account (diagnostics/tests).
func (h *Hub) SubscriberCount(userID int64) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[userID])
}

// Shutdown closes every subscriber channel so streaming handlers return.
func (h *Hub) Shutdown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return
	}
	h.done = true
	for userID, chans := range h.subs {
		for ch := range chans {
			close(ch)
		}
		delete(h.subs, userID)
	}
}

func (h *Hub) removeLocked(userID int64, ch chan Event) bool {
	chans, ok := h.subs[userID]
	if !ok {
		return false
	}
	if _, exists := chans[ch]; !exists {
		return false
	}
	delete(chans, ch)
	if len(chans) == 0 {
		delete(h.subs, userID)
	}
	return true
}
