package daemon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
	"github.com/ivanvanderbyl/browser-harness/internal/daemon"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
)

type mockFrame struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    any             `json:"result,omitempty"`
}

func startMockCDPServer(t *testing.T, onMethod func(method string)) (string, func()) {
	t.Helper()
	var connsMu sync.Mutex
	var activeConns []*websocket.Conn

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
		connsMu.Lock()
		activeConns = append(activeConns, conn)
		connsMu.Unlock()
		defer conn.CloseNow()

		var mu sync.Mutex
		reply := func(f mockFrame) {
			b, _ := json.Marshal(f)
			mu.Lock()
			defer mu.Unlock()
			_ = conn.Write(context.Background(), websocket.MessageText, b)
		}

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg mockFrame
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			if onMethod != nil {
				onMethod(msg.Method)
			}
			switch msg.Method {
			case "Target.getTargets":
				reply(mockFrame{
					ID: msg.ID,
					Result: map[string]any{
						"targetInfos": []map[string]any{
							{"targetId": "TAB1", "type": "page", "title": "Tab One", "url": "https://one.test"},
							{"targetId": "TAB2", "type": "page", "title": "Tab Two", "url": "https://two.test"},
						},
					},
				})
			case "Target.attachToTarget":
				var p struct {
					TargetID string `json:"targetId"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				reply(mockFrame{ID: msg.ID, Result: map[string]any{"sessionId": "S-" + p.TargetID}})
			case "Runtime.evaluate":
				reply(mockFrame{
					ID: msg.ID,
					Result: map[string]any{
						"result": map[string]any{
							"type": "object",
							"value": map[string]any{
								"url":   "https://two.test",
								"title": "Tab Two",
							},
						},
					},
				})
			case "Custom.ping":
				reply(mockFrame{
					ID:     msg.ID,
					Result: map[string]any{"pong": true, "sessionId": msg.SessionID},
				})
			default:
				reply(mockFrame{ID: msg.ID, Result: map[string]any{}})
			}
		}
	}))
	t.Cleanup(srv.Close)

	dropAll := func() {
		connsMu.Lock()
		defer connsMu.Unlock()
		for _, c := range activeConns {
			_ = c.CloseNow()
		}
	}
	return "ws" + strings.TrimPrefix(srv.URL, "http"), dropAll
}

func startTestDaemon(t *testing.T, discover func(context.Context, chrome.Config) (*chrome.Endpoint, error)) (string, *daemon.Server, <-chan error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bh-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "d.sock")

	srv := daemon.NewServer(daemon.ServerConfig{
		SocketPath:   sockPath,
		IdleTimeout:  5 * time.Minute,
		DiscoverFunc: discover,
	})
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Start(context.Background())
	}()
	t.Cleanup(srv.Shutdown)
	return sockPath, srv, errCh
}

func dialWhenReady(t *testing.T, ctx context.Context, sockPath string, errCh <-chan error) *daemon.Client {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("daemon Start failed early: %v", err)
		default:
		}
		c, err := daemon.Dial(ctx, sockPath)
		if err == nil {
			return c
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("failed to connect to daemon at %s", sockPath)
	return nil
}

func TestDaemonLifecyclePersistenceParallelAndShutdownClosesNoTabs(t *testing.T) {
	var closeTargetCalled atomic.Bool
	wsURL, _ := startMockCDPServer(t, func(method string) {
		if method == "Target.closeTarget" {
			closeTargetCalled.Store(true)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sockPath, _, errCh := startTestDaemon(t, func(context.Context, chrome.Config) (*chrome.Endpoint, error) {
		return &chrome.Endpoint{WebSocketURL: wsURL + "?token=secret-token", Source: "mock"}, nil
	})

	c1 := dialWhenReady(t, ctx, sockPath, errCh)
	defer c1.Close()

	// Duplicate daemon on same socket must fail lock acquisition.
	dupSrv := daemon.NewServer(daemon.ServerConfig{SocketPath: sockPath})
	require.Error(t, dupSrv.Start(ctx))

	var switched harness.TabInfo
	require.NoError(t, c1.Call(ctx, "tabs.switch", daemon.TargetIDParams{TargetID: "TAB2"}, &switched))
	assert.Equal(t, "TAB2", switched.TargetID)

	c2, err := daemon.Dial(ctx, sockPath)
	require.NoError(t, err)
	defer c2.Close()

	var status daemon.StatusInfo
	require.NoError(t, c2.Call(ctx, "status", nil, &status))
	assert.True(t, status.Connected)
	assert.Equal(t, "TAB2", status.ActiveTargetID)
	assert.NotContains(t, status.ChromeURL, "secret-token", "status must sanitize auth query tokens")

	// Parallel cdp.send + page.info calls.
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 3 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			cli, err := daemon.Dial(ctx, sockPath)
			if err != nil {
				errs <- err
				return
			}
			defer cli.Close()
			var info harness.PageInfo
			if err := cli.Call(ctx, "page.info", nil, &info); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			cli, err := daemon.Dial(ctx, sockPath)
			if err != nil {
				errs <- err
				return
			}
			defer cli.Close()
			var out struct {
				Result json.RawMessage `json:"result"`
			}
			if err := cli.Call(ctx, "cdp.send", daemon.CDPSendParams{Method: "Custom.ping"}, &out); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.NoError(t, c2.Call(ctx, "shutdown", nil, nil))
	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not exit after shutdown")
	}

	assert.False(t, closeTargetCalled.Load(), "shutdown must never close user browser tabs")
	_, err = os.Stat(sockPath)
	assert.True(t, os.IsNotExist(err))
	_, err = os.Stat(sockPath + ".pid")
	assert.True(t, os.IsNotExist(err))
}

func TestDaemonReconnectsAfterBrowserDrop(t *testing.T) {
	wsURL, dropAll := startMockCDPServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var discoverCalls atomic.Int32
	sockPath, _, errCh := startTestDaemon(t, func(context.Context, chrome.Config) (*chrome.Endpoint, error) {
		discoverCalls.Add(1)
		return &chrome.Endpoint{WebSocketURL: wsURL, Source: "mock"}, nil
	})

	cli := dialWhenReady(t, ctx, sockPath, errCh)
	defer cli.Close()

	var info harness.PageInfo
	require.NoError(t, cli.Call(ctx, "page.info", nil, &info))
	assert.Equal(t, int32(1), discoverCalls.Load())

	// Drop the underlying browser WebSocket connection.
	dropAll()
	time.Sleep(50 * time.Millisecond)

	// Next call must automatically re-discover and reconnect.
	require.NoError(t, cli.Call(ctx, "page.info", nil, &info))
	assert.Equal(t, int32(2), discoverCalls.Load())
}
