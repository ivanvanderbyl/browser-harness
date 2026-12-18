package cdp

import (
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/chromedp/cdproto/cdp/jsonv2"
)

const (
	eventBufferSize = 64
	wildcardSession = "*"
)

type eventKey struct {
	sessionID string
	method    string
}

type eventSub struct {
	ch        chan jsonv2.Value
	sessionID string
}

type eventHub struct {
	logger *slog.Logger
	mu     sync.Mutex
	closed bool
	nextID uint64
	subs   map[eventKey]map[uint64]*eventSub
}

func newEventHub(logger *slog.Logger) *eventHub {
	return &eventHub{
		logger: logger,
		subs:   make(map[eventKey]map[uint64]*eventSub),
	}
}

func (h *eventHub) subscribe(sessionID, method string) (<-chan jsonv2.Value, func()) {
	ch := make(chan jsonv2.Value, eventBufferSize)
	key := eventKey{sessionID: sessionID, method: method}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	h.nextID++
	id := h.nextID
	if h.subs[key] == nil {
		h.subs[key] = make(map[uint64]*eventSub)
	}
	h.subs[key][id] = &eventSub{ch: ch, sessionID: sessionID}
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			group := h.subs[key]
			if group == nil {
				return
			}
			if sub, ok := group[id]; ok {
				delete(group, id)
				close(sub.ch)
				if len(group) == 0 {
					delete(h.subs, key)
				}
			}
		})
	}
	return ch, cancel
}

func (h *eventHub) dispatch(sessionID, method string, params jsonv2.Value) {
	payload := jsonv2.Value(append([]byte(nil), params...))

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}

	keys := []eventKey{{sessionID: sessionID, method: method}}
	if sessionID != wildcardSession {
		keys = append(keys, eventKey{sessionID: wildcardSession, method: method})
	}
	for _, key := range keys {
		for _, sub := range h.subs[key] {
			select {
			case sub.ch <- payload:
			default:
				h.logger.Warn("cdp: dropping event for slow subscriber", "method", method, "sessionId", sessionID)
			}
		}
	}
}

func (h *eventHub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for _, group := range h.subs {
		for _, sub := range group {
			close(sub.ch)
		}
	}
	h.subs = make(map[eventKey]map[uint64]*eventSub)
}

func (h *eventHub) on(sessionID, method string, fn func(params json.RawMessage)) func() {
	ch, cancel := h.subscribe(sessionID, method)
	go func() {
		for raw := range ch {
			if fn != nil {
				fn(json.RawMessage(raw))
			}
		}
	}()
	return cancel
}

// On registers a callback for browser-level events (empty sessionId) matching method.
func (c *Client) On(method string, fn func(params json.RawMessage)) func() {
	return c.hub.on("", method, fn)
}

// OnAny registers a callback for events matching method across all sessions.
func (c *Client) OnAny(method string, fn func(params json.RawMessage)) func() {
	return c.hub.on(wildcardSession, method, fn)
}
