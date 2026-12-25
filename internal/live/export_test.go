package live

// Receive takes a notification as if it came from the bus.
func (h *Hub) Receive(payload string) { h.receive(payload) }
