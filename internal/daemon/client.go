package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
)

// Client communicates with the background browser-harness daemon over IPC.
type Client struct {
	conn   net.Conn
	nextID atomic.Int64

	writeMu sync.Mutex
	readMu  sync.Mutex
	scanner *bufio.Scanner
}

// Dial connects to a running daemon at socketPath.
func Dial(ctx context.Context, socketPath string) (*Client, error) {
	if socketPath == "" {
		socketPath = DefaultSocketPath()
	}
	type dialRes struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialRes, 1)
	go func() {
		c, err := dialIPC(socketPath)
		ch <- dialRes{conn: c, err: err}
	}()

	select {
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		sc := bufio.NewScanner(res.conn)
		sc.Buffer(make([]byte, 64*1024), 32<<20)
		return &Client{conn: res.conn, scanner: sc}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close closes the IPC connection.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// Call sends a JSON-RPC request to the daemon and decodes the response into dst.
func (c *Client) Call(ctx context.Context, method string, params, dst any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}

	req := Request{
		ID:     c.nextID.Add(1),
		Method: method,
		Params: rawParams,
	}
	line, err := json.Marshal(req)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetDeadline(dl)
		defer func() { _ = c.conn.SetDeadline(time.Time{}) }()
	}

	c.readMu.Lock()
	defer c.readMu.Unlock()

	c.writeMu.Lock()
	_, err = c.conn.Write(line)
	c.writeMu.Unlock()
	if err != nil {
		return err
	}

	if !c.scanner.Scan() {
		if err := c.scanner.Err(); err != nil {
			return err
		}
		return fmt.Errorf("daemon closed connection while executing %s", method)
	}

	var resp Response
	if err := json.Unmarshal(c.scanner.Bytes(), &resp); err != nil {
		return fmt.Errorf("decode daemon response: %w", err)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if dst != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, dst); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

// EnsureOptions controls auto-spawning the background daemon.
type EnsureOptions struct {
	SocketPath string
	Chrome     chrome.Config
}

// EnsureRunning returns a live Client, auto-spawning the background daemon if needed.
func EnsureRunning(ctx context.Context, opts EnsureOptions) (*Client, error) {
	sock := opts.SocketPath
	if sock == "" {
		sock = DefaultSocketPath()
	}

	if client, err := probeHealthy(ctx, sock); err == nil {
		return client, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate executable to start daemon: %w", err)
	}

	// Global flags MUST precede the subcommand in cmd/browser-harness/main.go.
	args := []string{"--socket", sock}
	if opts.Chrome.CDPURL != "" {
		args = append(args, "--cdp-url", opts.Chrome.CDPURL)
	}
	if opts.Chrome.Port > 0 {
		args = append(args, "--port", strconv.Itoa(opts.Chrome.Port))
	}
	if opts.Chrome.ProfileDir != "" {
		args = append(args, "--profile-dir", opts.Chrome.ProfileDir)
	}
	if opts.Chrome.Binary != "" {
		args = append(args, "--chrome-binary", opts.Chrome.Binary)
	}
	if opts.Chrome.Launch {
		args = append(args, "--launch")
	}
	if opts.Chrome.Headless {
		args = append(args, "--headless")
	}
	args = append(args, "daemon", "start", "--foreground")

	logPath := sock + ".log"
	_ = os.MkdirAll(filepath.Dir(logPath), 0o700)
	logFile, logErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)

	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	if logErr == nil {
		cmd.Stderr = logFile
	} else {
		cmd.Stderr = nil
	}
	detachCmd(cmd)
	err = cmd.Start()
	if logFile != nil {
		_ = logFile.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("spawn daemon: %w", err)
	}
	_ = cmd.Process.Release()

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	delay := 25 * time.Millisecond
	for {
		if client, err := probeHealthy(waitCtx, sock); err == nil {
			return client, nil
		}
		select {
		case <-time.After(delay):
			if delay < 250*time.Millisecond {
				delay *= 2
			}
		case <-waitCtx.Done():
			if tail := readLogTail(logPath, 512); tail != "" {
				return nil, fmt.Errorf("timed out waiting for daemon at %s: %w (daemon log: %s)", sock, waitCtx.Err(), tail)
			}
			return nil, fmt.Errorf("timed out waiting for daemon at %s: %w", sock, waitCtx.Err())
		}
	}
}

func readLogTail(path string, maxBytes int) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return ""
	}
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	return strings.TrimSpace(string(b))
}

func probeHealthy(ctx context.Context, sock string) (*Client, error) {
	probeCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	client, err := Dial(probeCtx, sock)
	if err != nil {
		return nil, err
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if err := client.Call(probeCtx, "health", nil, &out); err != nil || !out.OK {
		_ = client.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("daemon unhealthy")
	}
	return client, nil
}
