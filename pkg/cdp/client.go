package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/cdp/jsonv2"
	"github.com/coder/websocket"
)

const defaultReadLimit = 128 << 20 // 128 MiB to accommodate screenshots and large DOM snapshots.

// ErrClosed is returned when operations are attempted on or aborted by a closed Client.
var ErrClosed = errors.New("cdp: connection closed")

// ProtocolError represents a JSON-RPC error returned by Chrome DevTools Protocol.
type ProtocolError struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *ProtocolError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

type dialConfig struct {
	readLimit  int64
	logger     *slog.Logger
	httpClient *http.Client
	headers    http.Header
}

// DialOption configures Dial behavior.
type DialOption func(*dialConfig)

// WithReadLimit overrides the maximum incoming WebSocket message size in bytes.
func WithReadLimit(limit int64) DialOption {
	return func(c *dialConfig) {
		if limit > 0 {
			c.readLimit = limit
		}
	}
}

// WithLogger sets a structured logger for diagnostic events.
func WithLogger(logger *slog.Logger) DialOption {
	return func(c *dialConfig) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// WithHTTPClient sets the HTTP client used for the WebSocket upgrade handshake.
func WithHTTPClient(client *http.Client) DialOption {
	return func(c *dialConfig) {
		c.httpClient = client
	}
}

// WithHeaders sets additional HTTP headers on the WebSocket upgrade request.
func WithHeaders(headers http.Header) DialOption {
	return func(c *dialConfig) {
		c.headers = headers
	}
}

type rpcMessage struct {
	ID        int64          `json:"id,omitempty,omitzero"`
	SessionID string         `json:"sessionId,omitempty,omitzero"`
	Method    string         `json:"method,omitempty,omitzero"`
	Params    jsonv2.Value   `json:"params,omitempty,omitzero"`
	Result    jsonv2.Value   `json:"result,omitempty,omitzero"`
	Error     *ProtocolError `json:"error,omitempty,omitzero"`
}

type rpcResponse struct {
	result jsonv2.Value
	err    error
}

// Client is a multiplexed WebSocket JSON-RPC 2.0 client for the Chrome DevTools Protocol.
// It implements github.com/chromedp/cdproto/cdp.Session for browser-level commands and events.
type Client struct {
	conn   *websocket.Conn
	logger *slog.Logger

	nextID atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan rpcResponse
	closed    bool

	hub *eventHub

	done      chan struct{}
	closeOnce sync.Once
	errMu     sync.Mutex
	closeErr  error
}

var _ cdpc.Session = (*Client)(nil)

// Dial connects to a Chrome DevTools Protocol WebSocket endpoint.
func Dial(ctx context.Context, wsURL string, opts ...DialOption) (*Client, error) {
	cfg := dialConfig{
		readLimit: defaultReadLimit,
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	dialOpts := &websocket.DialOptions{
		HTTPClient: cfg.httpClient,
		HTTPHeader: cfg.headers,
	}
	conn, _, err := websocket.Dial(ctx, wsURL, dialOpts)
	if err != nil {
		return nil, redactDialError(wsURL, err)
	}
	conn.SetReadLimit(cfg.readLimit)

	c := &Client{
		conn:    conn,
		logger:  cfg.logger,
		pending: make(map[int64]chan rpcResponse),
		hub:     newEventHub(cfg.logger),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Call implements cdproto/cdp.Session for browser-level commands (empty sessionId).
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	return c.callSession(ctx, "", method, params, result)
}

// Subscribe implements cdproto/cdp.Session for browser-level events (empty sessionId).
func (c *Client) Subscribe(method string) (<-chan jsonv2.Value, func()) {
	return c.hub.subscribe("", method)
}

// SendRaw executes an arbitrary CDP command on an optional sessionID and returns the raw JSON result.
func (c *Client) SendRaw(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	var raw jsonv2.Value
	if err := c.callSession(ctx, sessionID, method, params, &raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.RawMessage(raw), nil
}

func (c *Client) callSession(ctx context.Context, sessionID, method string, params, result any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	var encodedParams jsonv2.Value
	if params != nil {
		b, err := jsonv2.Marshal(params)
		if err != nil {
			return fmt.Errorf("marshal %s params: %w", method, err)
		}
		encodedParams = jsonv2.Value(b)
	}

	id := c.nextID.Add(1)
	msg := rpcMessage{
		ID:        id,
		SessionID: sessionID,
		Method:    method,
		Params:    encodedParams,
	}
	payload, err := jsonv2.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal %s envelope: %w", method, err)
	}

	respCh := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return c.closedError()
	}
	c.pending[id] = respCh
	c.pendingMu.Unlock()

	cleanupPending := func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}

	if err := c.conn.Write(ctx, websocket.MessageText, payload); err != nil {
		cleanupPending()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("write %s: %w", method, err)
	}

	select {
	case resp := <-respCh:
		if resp.err != nil {
			return resp.err
		}
		if result != nil && len(resp.result) > 0 {
			if err := jsonv2.Unmarshal(resp.result, result); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		cleanupPending()
		return ctx.Err()
	case <-c.done:
		cleanupPending()
		return c.closedError()
	}
}

func (c *Client) readLoop() {
	var loopErr error
	defer func() {
		c.shutdown(loopErr)
	}()

	for {
		_, data, err := c.conn.Read(context.Background())
		if err != nil {
			loopErr = err
			return
		}

		var msg rpcMessage
		if err := jsonv2.Unmarshal(data, &msg); err != nil {
			c.logger.Warn("cdp: failed to decode incoming frame", "error", err)
			continue
		}

		if msg.ID != 0 {
			c.pendingMu.Lock()
			ch, ok := c.pending[msg.ID]
			if ok {
				delete(c.pending, msg.ID)
			}
			c.pendingMu.Unlock()
			if ok {
				var resp rpcResponse
				if msg.Error != nil {
					resp.err = msg.Error
				} else {
					resp.result = msg.Result
				}
				ch <- resp
			}
			continue
		}

		if msg.Method != "" {
			c.hub.dispatch(msg.SessionID, msg.Method, msg.Params)
		}
	}
}

// Close closes the underlying WebSocket connection and terminates all pending calls and subscriptions.
func (c *Client) Close() error {
	c.shutdown(nil)
	<-c.done
	return nil
}

// Done returns a channel that is closed when the WebSocket read loop terminates.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Err returns the reason the client closed, or nil if still connected.
func (c *Client) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.closeErr
}

func (c *Client) closedError() error {
	c.errMu.Lock()
	err := c.closeErr
	c.errMu.Unlock()
	if err != nil {
		return err
	}
	return ErrClosed
}

func (c *Client) shutdown(cause error) {
	c.closeOnce.Do(func() {
		if cause != nil {
			c.setCloseErr(fmt.Errorf("%w: %w", ErrClosed, cause))
		} else {
			c.setCloseErr(ErrClosed)
		}

		_ = c.conn.Close(websocket.StatusNormalClosure, "client closed")

		c.pendingMu.Lock()
		c.closed = true
		pending := c.pending
		c.pending = make(map[int64]chan rpcResponse)
		c.pendingMu.Unlock()

		closedErr := c.closedError()
		for _, ch := range pending {
			ch <- rpcResponse{err: closedErr}
		}

		c.hub.closeAll()
		close(c.done)
	})
}

func redactDialError(wsURL string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("dial cdp %s: %w", SanitizeURL(wsURL), err)
	}
	msg := err.Error()
	if parsed, pErr := url.Parse(wsURL); pErr == nil {
		if parsed.RawQuery != "" {
			msg = strings.ReplaceAll(msg, "?"+parsed.RawQuery, "")
		}
		if parsed.User != nil {
			msg = strings.ReplaceAll(msg, parsed.User.String()+"@", "")
		}
	}
	return fmt.Errorf("dial cdp %s: %s", SanitizeURL(wsURL), msg)
}

func (c *Client) setCloseErr(err error) {
	c.errMu.Lock()
	if c.closeErr == nil {
		c.closeErr = err
	}
	c.errMu.Unlock()
}
