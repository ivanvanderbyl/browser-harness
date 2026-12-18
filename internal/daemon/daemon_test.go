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
	"testing"
	"time"

	"github.com/coder/websocket"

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

func startMockCDPServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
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
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestDaemonLifecyclePersistenceParallelAndShutdown(t *testing.T) {
	wsURL := startMockCDPServer(t)
	// Use short /tmp dir so Unix socket path stays under macOS 104-byte sun_path limit.
	dir, err := os.MkdirTemp("", "bh-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "d.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := daemon.NewServer(daemon.ServerConfig{
		SocketPath:  sockPath,
		IdleTimeout: 5 * time.Minute,
		DiscoverFunc: func(context.Context, chrome.Config) (*chrome.Endpoint, error) {
			return &chrome.Endpoint{WebSocketURL: wsURL, Source: "mock"}, nil
		},
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Start(ctx)
	}()

	// Wait until socket is ready.
	var c1 *daemon.Client
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("daemon Start failed early: %v", err)
		default:
		}
		var err error
		c1, err = daemon.Dial(ctx, sockPath)
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if c1 == nil {
		t.Fatalf("failed to connect to daemon at %s", sockPath)
	}
	defer c1.Close()

	// Second daemon on same socket must fail lock acquisition.
	dupSrv := daemon.NewServer(daemon.ServerConfig{SocketPath: sockPath})
	if err := dupSrv.Start(ctx); err == nil {
		t.Fatalf("expected duplicate daemon Start to fail lock acquisition")
	}

	// Switch tab on connection 1.
	var switched harness.TabInfo
	if err := c1.Call(ctx, "tabs.switch", daemon.TargetIDParams{TargetID: "TAB2"}, &switched); err != nil {
		t.Fatalf("tabs.switch failed: %v", err)
	}
	if switched.TargetID != "TAB2" {
		t.Fatalf("expected TAB2, got %+v", switched)
	}

	// Verify persistence on connection 2 + parallel calls.
	c2, err := daemon.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("second Dial failed: %v", err)
	}
	defer c2.Close()

	var status daemon.StatusInfo
	if err := c2.Call(ctx, "status", nil, &status); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	if !status.Connected || status.ActiveTargetID != "TAB2" {
		t.Fatalf("expected connected TAB2 across separate client connections, got %+v", status)
	}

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
		t.Fatal(err)
	}

	// Clean shutdown removes socket and PID files.
	if err := c2.Call(ctx, "shutdown", nil, nil); err != nil {
		t.Fatalf("shutdown call failed: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("srv.Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not exit after shutdown")
	}

	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket %s to be removed on shutdown, err=%v", sockPath, err)
	}
	if _, err := os.Stat(sockPath + ".pid"); !os.IsNotExist(err) {
		t.Fatalf("expected pid file to be removed on shutdown, err=%v", err)
	}
}
