package cdp

import (
	"context"
	"encoding/json"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/cdp/jsonv2"
	"github.com/chromedp/cdproto/target"
)

// Session scopes CDP commands and event subscriptions to a specific flat target sessionId.
type Session struct {
	client *Client
	id     string
}

var _ cdpc.Session = (*Session)(nil)

// Session returns a Session handle bound to the given flat sessionId.
func (c *Client) Session(sessionID string) *Session {
	return &Session{client: c, id: sessionID}
}

// ID returns the CDP flat session identifier.
func (s *Session) ID() string {
	return s.id
}

// Client returns the underlying browser-level Client.
func (s *Session) Client() *Client {
	return s.client
}

// Call implements cdproto/cdp.Session for target-scoped commands.
func (s *Session) Call(ctx context.Context, method string, params, result any) error {
	return s.client.callSession(ctx, s.id, method, params, result)
}

// Subscribe implements cdproto/cdp.Session for target-scoped events.
func (s *Session) Subscribe(method string) (<-chan jsonv2.Value, func()) {
	return s.client.hub.subscribe(s.id, method)
}

// SendRaw executes an arbitrary CDP method on this session.
func (s *Session) SendRaw(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return s.client.SendRaw(ctx, s.id, method, params)
}

// On registers a callback for events matching method on this session.
func (s *Session) On(method string, fn func(params json.RawMessage)) func() {
	return s.client.hub.on(s.id, method, fn)
}

// AttachTarget attaches to a CDP target using flatten=true and returns its Session.
func (c *Client) AttachTarget(ctx context.Context, targetID target.ID) (*Session, error) {
	flatten := true
	res, err := cdpc.Call(ctx, c, target.AttachToTarget, target.AttachToTargetParams{
		TargetID: targetID,
		Flatten:  &flatten,
	})
	if err != nil {
		return nil, err
	}
	return c.Session(string(res.SessionID)), nil
}

// DetachTarget detaches a flat CDP session.
func (c *Client) DetachTarget(ctx context.Context, sessionID string) error {
	_, err := cdpc.Call(ctx, c, target.DetachFromTarget, target.DetachFromTargetParams{
		SessionID: target.SessionID(sessionID),
	})
	return err
}
