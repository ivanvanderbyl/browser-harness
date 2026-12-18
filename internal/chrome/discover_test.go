package chrome_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
)

func TestParseDevToolsActivePort(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		port    int
		wsPath  string
		wantErr bool
	}{
		{
			name:   "valid unix newlines",
			data:   "9222\n/devtools/browser/1234-5678\n",
			port:   9222,
			wsPath: "/devtools/browser/1234-5678",
		},
		{
			name:   "valid crlf",
			data:   "45123\r\n/devtools/browser/abc\r\n",
			port:   45123,
			wsPath: "/devtools/browser/abc",
		},
		{
			name:    "single line",
			data:    "9222\n",
			wantErr: true,
		},
		{
			name:    "invalid port",
			data:    "notaport\n/devtools/browser/abc\n",
			wantErr: true,
		},
		{
			name:    "missing leading slash",
			data:    "9222\ndevtools/browser/abc\n",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			port, wsPath, err := chrome.ParseDevToolsActivePort([]byte(tc.data))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.port, port)
			assert.Equal(t, tc.wsPath, wsPath)
		})
	}
}

func TestDiscoverDevToolsActivePortRejectsStaleAndAcceptsLive(t *testing.T) {
	lnClosed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	closedPort := lnClosed.Addr().(*net.TCPAddr).Port
	_ = lnClosed.Close()

	staleDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(staleDir, "DevToolsActivePort"),
		fmt.Appendf(nil, "%d\n/devtools/browser/stale\n", closedPort),
		0o600,
	))

	// Must not return stale port when explicit ProfileDir only has closed port (if no other live browser exists, should either skip stale or pick a real live one).
	lnLive, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer lnLive.Close()
	livePort := lnLive.Addr().(*net.TCPAddr).Port

	liveDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(liveDir, "DevToolsActivePort"),
		fmt.Appendf(nil, "%d\n/devtools/browser/live-id\n", livePort),
		0o600,
	))

	ep, err := chrome.Discover(context.Background(), chrome.Config{ProfileDir: liveDir})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/live-id", livePort), ep.WebSocketURL)
	assert.Equal(t, "DevToolsActivePort", ep.Source)

	// Doctor marks stale candidate as "stale".
	report := chrome.Doctor(context.Background(), chrome.Config{ProfileDir: staleDir})
	require.NotEmpty(t, report.Candidates)
	assert.Equal(t, "stale", report.Candidates[0].Status)
}

func TestDiscoverPrecedenceFlagAndEnv(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/version" {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"webSocketDebuggerUrl": "ws://127.0.0.1:9999/devtools/browser/from-http",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("BROWSER_HARNESS_CDP_URL", "ws://127.0.0.1:1111/from-env")

	ep, err := chrome.Discover(context.Background(), chrome.Config{CDPURL: "ws://127.0.0.1:2222/from-flag"})
	require.NoError(t, err)
	assert.Equal(t, "ws://127.0.0.1:2222/from-flag", ep.WebSocketURL)
	assert.Equal(t, "flag:--cdp-url", ep.Source)

	ep, err = chrome.Discover(context.Background(), chrome.Config{})
	require.NoError(t, err)
	assert.Equal(t, "ws://127.0.0.1:1111/from-env", ep.WebSocketURL)
	assert.Equal(t, "env:BROWSER_HARNESS_CDP_URL", ep.Source)

	ep, err = chrome.Discover(context.Background(), chrome.Config{CDPURL: srv.URL})
	require.NoError(t, err)
	assert.Contains(t, ep.WebSocketURL, "/from-http")
}

func TestUnreachableCDPURLErrorOmitsToken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	_, err = chrome.Discover(context.Background(), chrome.Config{
		CDPURL: fmt.Sprintf("http://127.0.0.1:%d?token=topsecret-auth-token", port),
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "topsecret-auth-token")
}
