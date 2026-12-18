package cdp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/coder/websocket"

	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
)

type mockFrame struct {
	ID        int64              `json:"id,omitempty"`
	SessionID string             `json:"sessionId,omitempty"`
	Method    string             `json:"method,omitempty"`
	Params    json.RawMessage    `json:"params,omitempty"`
	Result    any                `json:"result,omitempty"`
	Error     *cdp.ProtocolError `json:"error,omitempty"`
}

func startMockCDP(t *testing.T, handler func(conn *websocket.Conn, writeMu *sync.Mutex, msg mockFrame)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(128 << 20)
		defer conn.CloseNow()

		var writeMu sync.Mutex
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg mockFrame
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			go handler(conn, &writeMu, msg)
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func writeMockFrame(t *testing.T, conn *websocket.Conn, mu *sync.Mutex, frame mockFrame) {
	t.Helper()
	b, err := json.Marshal(frame)
	if err != nil {
		t.Errorf("marshal mock frame: %v", err)
		return
	}
	mu.Lock()
	defer mu.Unlock()
	_ = conn.Write(context.Background(), websocket.MessageText, b)
}

func TestClientTypedCallsAndRaw(t *testing.T) {
	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Target.getTargets":
			writeMockFrame(t, conn, mu, mockFrame{
				ID: msg.ID,
				Result: map[string]any{
					"targetInfos": []map[string]any{
						{"targetId": "T1", "type": "page", "title": "Example", "url": "https://example.com"},
					},
				},
			})
		case "Target.attachToTarget":
			writeMockFrame(t, conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"sessionId": "S1"},
			})
		case "Page.navigate":
			if msg.SessionID != "S1" {
				writeMockFrame(t, conn, mu, mockFrame{
					ID:    msg.ID,
					Error: &cdp.ProtocolError{Code: -32000, Message: "wrong session"},
				})
				return
			}
			writeMockFrame(t, conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]any{"frameId": "F1"},
			})
		case "Custom.echo":
			writeMockFrame(t, conn, mu, mockFrame{
				ID:        msg.ID,
				SessionID: msg.SessionID,
				Result:    map[string]any{"echo": json.RawMessage(msg.Params)},
			})
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer client.Close()

	targets, err := cdpc.Call(ctx, client, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatalf("GetTargets failed: %v", err)
	}
	if len(targets.TargetInfos) != 1 || targets.TargetInfos[0].TargetID != "T1" {
		t.Fatalf("unexpected targets: %+v", targets.TargetInfos)
	}

	sess, err := client.AttachTarget(ctx, "T1")
	if err != nil {
		t.Fatalf("AttachTarget failed: %v", err)
	}
	if sess.ID() != "S1" {
		t.Fatalf("expected session S1, got %q", sess.ID())
	}

	navRes, err := cdpc.Call(ctx, sess, page.Navigate, page.NavigateParams{URL: "https://example.com"})
	if err != nil {
		t.Fatalf("Page.navigate failed: %v", err)
	}
	if navRes.FrameID != "F1" {
		t.Fatalf("expected frame F1, got %q", navRes.FrameID)
	}

	raw, err := sess.SendRaw(ctx, "Custom.echo", map[string]string{"hello": "world"})
	if err != nil {
		t.Fatalf("SendRaw failed: %v", err)
	}
	if !strings.Contains(string(raw), `"world"`) {
		t.Fatalf("unexpected SendRaw result: %s", raw)
	}
}

func TestConcurrentOutOfOrderResponses(t *testing.T) {
	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		var p struct {
			N int `json:"n"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		// Reverse delay so higher N finishes first.
		time.Sleep(time.Duration(10-p.N) * 3 * time.Millisecond)
		writeMockFrame(t, conn, mu, mockFrame{
			ID:     msg.ID,
			Result: map[string]int{"n": p.N},
		})
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer client.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := range 10 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			raw, err := client.SendRaw(ctx, "", "Test.ping", map[string]int{"n": n})
			if err != nil {
				errs <- err
				return
			}
			var got struct {
				N int `json:"n"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				errs <- err
				return
			}
			if got.N != n {
				errs <- fmt.Errorf("got n=%d want %d", got.N, n)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestProtocolErrorAndCancellation(t *testing.T) {
	unblock := make(chan struct{})
	defer close(unblock)

	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Test.fail":
			writeMockFrame(t, conn, mu, mockFrame{
				ID: msg.ID,
				Error: &cdp.ProtocolError{
					Code:    -32601,
					Message: "Method not found",
					Data:    "nope",
				},
			})
		case "Test.hang":
			<-unblock
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer client.Close()

	_, err = client.SendRaw(ctx, "", "Test.fail", nil)
	var perr *cdp.ProtocolError
	if !errors.As(err, &perr) {
		t.Fatalf("expected *cdp.ProtocolError, got %T: %v", err, err)
	}
	if perr.Code != -32601 || perr.Data != "nope" {
		t.Fatalf("unexpected ProtocolError: %+v", perr)
	}

	cancelCtx, cancelCall := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelCall()
	_, err = client.SendRaw(cancelCtx, "", "Test.hang", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestSessionScopedEventsAndIterator(t *testing.T) {
	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		if msg.Method == "Page.trigger" {
			writeMockFrame(t, conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
			// Emit event on another session (should NOT reach S1)
			writeMockFrame(t, conn, mu, mockFrame{
				SessionID: "S2",
				Method:    "Page.loadEventFired",
				Params:    json.RawMessage(`{"timestamp":100}`),
			})
			// Emit event on S1
			writeMockFrame(t, conn, mu, mockFrame{
				SessionID: "S1",
				Method:    "Page.loadEventFired",
				Params:    json.RawMessage(`{"timestamp":200}`),
			})
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer client.Close()

	s1 := client.Session("S1")
	evCtx, evCancel := context.WithTimeout(ctx, 2*time.Second)
	defer evCancel()

	// Create iterator before triggering command, just like Goto must do.
	seq := cdpc.Events(evCtx, s1, page.LoadEventFired)

	if _, err := s1.SendRaw(ctx, "Page.trigger", nil); err != nil {
		t.Fatalf("trigger failed: %v", err)
	}

	var got []float64
	for ev, err := range seq {
		if err != nil {
			t.Fatalf("event error: %v", err)
		}
		got = append(got, float64(ev.Timestamp))
		break
	}
	if len(got) != 1 || got[0] != 200 {
		t.Fatalf("expected [200], got %v", got)
	}
}

func TestLargePayloadAndCloseUnblocksPending(t *testing.T) {
	bigString := strings.Repeat("A", 2<<20) // 2 MiB > coder/websocket default 32 KiB
	inFlight := make(chan struct{})

	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		switch msg.Method {
		case "Page.big":
			writeMockFrame(t, conn, mu, mockFrame{
				ID:     msg.ID,
				Result: map[string]string{"data": bigString},
			})
		case "Page.block":
			select {
			case <-inFlight:
			default:
				close(inFlight)
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}

	raw, err := client.SendRaw(ctx, "", "Page.big", nil)
	if err != nil {
		t.Fatalf("big payload failed: %v", err)
	}
	if len(raw) < 2<<20 {
		t.Fatalf("expected >= 2MiB payload, got %d", len(raw))
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := client.SendRaw(ctx, "", "Page.block", nil)
		errCh <- err
	}()

	<-inFlight
	_ = client.Close()

	select {
	case err := <-errCh:
		if !errors.Is(err, cdp.ErrClosed) {
			t.Fatalf("expected ErrClosed, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight call did not unblock on Close")
	}
}

func TestHTTPDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/version":
			_ = json.NewEncoder(w).Encode(cdp.VersionInfo{
				Browser:              "Chrome/130.0.0.0",
				WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/browser/abc",
			})
		case "/json/list":
			_ = json.NewEncoder(w).Encode([]cdp.TargetInfo{
				{ID: "1", Type: "page", Title: "Home", URL: "https://example.com"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	ws, err := cdp.ResolveWebSocketURL(ctx, strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("ResolveWebSocketURL failed: %v", err)
	}
	if ws != "ws://127.0.0.1:9222/devtools/browser/abc" {
		t.Fatalf("unexpected ws url: %s", ws)
	}

	targets, err := cdp.ListTargets(ctx, srv.URL)
	if err != nil {
		t.Fatalf("ListTargets failed: %v", err)
	}
	if len(targets) != 1 || targets[0].ID != "1" {
		t.Fatalf("unexpected targets: %+v", targets)
	}
}
