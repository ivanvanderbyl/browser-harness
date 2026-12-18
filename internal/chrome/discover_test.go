package chrome

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
			port, wsPath, err := ParseDevToolsActivePort([]byte(tc.data))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got port=%d wsPath=%q", port, wsPath)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if port != tc.port || wsPath != tc.wsPath {
				t.Fatalf("got (%d, %q), want (%d, %q)", port, wsPath, tc.port, tc.wsPath)
			}
		})
	}
}

func TestDiscoverDevToolsActivePortRejectsStaleAndAcceptsLive(t *testing.T) {
	// Closed port -> stale
	lnClosed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := lnClosed.Addr().(*net.TCPAddr).Port
	_ = lnClosed.Close()

	staleDir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(staleDir, "DevToolsActivePort"),
		fmt.Appendf(nil, "%d\n/devtools/browser/stale\n", closedPort),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := probeDevToolsActivePort(filepath.Join(staleDir, "DevToolsActivePort")); err == nil {
		t.Fatalf("expected stale DevToolsActivePort to fail")
	}

	// Live port -> accepted
	lnLive, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnLive.Close()
	livePort := lnLive.Addr().(*net.TCPAddr).Port

	liveDir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(liveDir, "DevToolsActivePort"),
		fmt.Appendf(nil, "%d\n/devtools/browser/live-id\n", livePort),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	ep, err := Discover(context.Background(), Config{ProfileDir: liveDir})
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	want := fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/live-id", livePort)
	if ep.WebSocketURL != want {
		t.Fatalf("got %q, want %q", ep.WebSocketURL, want)
	}
	if ep.Source != "DevToolsActivePort" {
		t.Fatalf("got source %q, want DevToolsActivePort", ep.Source)
	}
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

	// Explicit flag wins over env.
	ep, err := Discover(context.Background(), Config{CDPURL: "ws://127.0.0.1:2222/from-flag"})
	if err != nil {
		t.Fatalf("Discover flag failed: %v", err)
	}
	if ep.WebSocketURL != "ws://127.0.0.1:2222/from-flag" || ep.Source != "flag:--cdp-url" {
		t.Fatalf("unexpected endpoint: %+v", ep)
	}

	// Env wins when flag empty.
	ep, err = Discover(context.Background(), Config{})
	if err != nil {
		t.Fatalf("Discover env failed: %v", err)
	}
	if ep.WebSocketURL != "ws://127.0.0.1:1111/from-env" || ep.Source != "env:BROWSER_HARNESS_CDP_URL" {
		t.Fatalf("unexpected endpoint: %+v", ep)
	}

	// HTTP resolution via --cdp-url.
	ep, err = Discover(context.Background(), Config{CDPURL: srv.URL})
	if err != nil {
		t.Fatalf("Discover http failed: %v", err)
	}
	if !strings.HasSuffix(ep.WebSocketURL, "/from-http") {
		t.Fatalf("unexpected ws url: %s", ep.WebSocketURL)
	}
}
