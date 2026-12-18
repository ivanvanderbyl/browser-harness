package cdp_test

import (
	"context"
	"encoding/json"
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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	assert.NoError(t, err)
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
	require.NoError(t, err)
	defer client.Close()

	targets, err := cdpc.Call(ctx, client, target.GetTargets, target.GetTargetsParams{})
	require.NoError(t, err)
	require.Len(t, targets.TargetInfos, 1)
	assert.Equal(t, target.ID("T1"), targets.TargetInfos[0].TargetID)

	sess, err := client.AttachTarget(ctx, "T1")
	require.NoError(t, err)
	assert.Equal(t, "S1", sess.ID())

	navRes, err := cdpc.Call(ctx, sess, page.Navigate, page.NavigateParams{URL: "https://example.com"})
	require.NoError(t, err)
	assert.Equal(t, cdpc.FrameID("F1"), navRes.FrameID)

	raw, err := sess.SendRaw(ctx, "Custom.echo", map[string]string{"hello": "world"})
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"world"`)
}

func TestConcurrentOutOfOrderResponses(t *testing.T) {
	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		var p struct {
			N int `json:"n"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		time.Sleep(time.Duration(10-p.N) * 3 * time.Millisecond)
		writeMockFrame(t, conn, mu, mockFrame{
			ID:     msg.ID,
			Result: map[string]int{"n": p.N},
		})
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := cdp.Dial(ctx, wsURL)
	require.NoError(t, err)
	defer client.Close()

	var wg sync.WaitGroup
	results := make([]int, 10)
	errs := make([]error, 10)
	for i := range 10 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			raw, err := client.SendRaw(ctx, "", "Test.ping", map[string]int{"n": n})
			if err != nil {
				errs[n] = err
				return
			}
			var got struct {
				N int `json:"n"`
			}
			errs[n] = json.Unmarshal(raw, &got)
			results[n] = got.N
		}(i)
	}
	wg.Wait()

	for i := range 10 {
		require.NoError(t, errs[i])
		assert.Equal(t, i, results[i])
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
	require.NoError(t, err)
	defer client.Close()

	_, err = client.SendRaw(ctx, "", "Test.fail", nil)
	var perr *cdp.ProtocolError
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, int64(-32601), perr.Code)
	assert.Equal(t, "nope", perr.Data)

	cancelCtx, cancelCall := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelCall()
	_, err = client.SendRaw(cancelCtx, "", "Test.hang", nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSessionScopedEventsAndIterator(t *testing.T) {
	wsURL := startMockCDP(t, func(conn *websocket.Conn, mu *sync.Mutex, msg mockFrame) {
		if msg.Method == "Page.trigger" {
			writeMockFrame(t, conn, mu, mockFrame{ID: msg.ID, Result: map[string]any{}})
			writeMockFrame(t, conn, mu, mockFrame{
				SessionID: "S2",
				Method:    "Page.loadEventFired",
				Params:    json.RawMessage(`{"timestamp":100}`),
			})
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
	require.NoError(t, err)
	defer client.Close()

	s1 := client.Session("S1")
	evCtx, evCancel := context.WithTimeout(ctx, 2*time.Second)
	defer evCancel()

	seq := cdpc.Events(evCtx, s1, page.LoadEventFired)

	_, err = s1.SendRaw(ctx, "Page.trigger", nil)
	require.NoError(t, err)

	var got []float64
	for ev, err := range seq {
		require.NoError(t, err)
		got = append(got, float64(ev.Timestamp))
		break
	}
	assert.Equal(t, []float64{200}, got)
}

func TestLargePayloadAndCloseUnblocksPending(t *testing.T) {
	bigString := strings.Repeat("A", 2<<20)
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
	require.NoError(t, err)

	raw, err := client.SendRaw(ctx, "", "Page.big", nil)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(raw), 2<<20)

	errCh := make(chan error, 1)
	go func() {
		_, err := client.SendRaw(ctx, "", "Page.block", nil)
		errCh <- err
	}()

	<-inFlight
	_ = client.Close()

	select {
	case err := <-errCh:
		require.ErrorIs(t, err, cdp.ErrClosed)
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight call did not unblock on Close")
	}
}

func TestHTTPDiscoveryAndFetchVersionPreservesQueryToken(t *testing.T) {
	var seenToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.URL.Query().Get("token")
		switch r.URL.Path {
		case "/json/version":
			_ = json.NewEncoder(w).Encode(cdp.VersionInfo{
				Browser:              "Chrome/130.0.0.0",
				WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/browser/abc?token=secret",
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
	ws, err := cdp.ResolveWebSocketURL(ctx, srv.URL+"?token=my-secret-token")
	require.NoError(t, err)
	assert.Equal(t, "my-secret-token", seenToken, "query token must be preserved on /json/version probe")
	assert.Equal(t, "ws://127.0.0.1:9222/devtools/browser/abc?token=secret", ws)

	targets, err := cdp.ListTargets(ctx, srv.URL)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	assert.Equal(t, "1", targets[0].ID)
}

func TestSanitizeURLAndTokenRedaction(t *testing.T) {
	assert.Equal(t, "wss://cloud.example:9222", cdp.SanitizeURL("wss://user:pass@cloud.example:9222/devtools/browser/id?token=secret123"))
	assert.Equal(t, "http://127.0.0.1:9222", cdp.SanitizeURL("http://127.0.0.1:9222/json/version?token=abc"))
	assert.Equal(t, "chrome://settings", cdp.SanitizeURL("chrome://settings?token=x"))

	_, err := cdp.Dial(context.Background(), "ws://127.0.0.1:1/devtools/browser/id?token=supersecret")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "supersecret")
}
