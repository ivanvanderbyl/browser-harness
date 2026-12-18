package daemon

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

const defaultIdleTimeout = 30 * time.Minute

// ServerConfig configures the persistent background daemon.
type ServerConfig struct {
	SocketPath  string
	Chrome      chrome.Config
	IdleTimeout time.Duration
	Logger      *slog.Logger
	// Optional overrides for testing.
	DiscoverFunc func(ctx context.Context, cfg chrome.Config) (*chrome.Endpoint, error)
}

// Server owns a persistent Chrome CDP WebSocket connection and serves CLI/MCP requests over IPC.
type Server struct {
	cfg       ServerConfig
	logger    *slog.Logger
	startedAt time.Time

	lockPath string
	pidPath  string
	lock     *fileLock
	ln       net.Listener

	connMu       sync.Mutex
	endpoint     *chrome.Endpoint
	cdpClient    *cdp.Client
	harness      *harness.Harness
	lastActivity time.Time

	shutdownOnce sync.Once
	shutdownCh   chan struct{}
}

// NewServer constructs a daemon Server.
func NewServer(cfg ServerConfig) *Server {
	if cfg.SocketPath == "" {
		cfg.SocketPath = DefaultSocketPath()
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultIdleTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.DiscoverFunc == nil {
		cfg.DiscoverFunc = chrome.Discover
	}
	return &Server{
		cfg:          cfg,
		logger:       logger,
		startedAt:    time.Now(),
		lockPath:     cfg.SocketPath + ".lock",
		pidPath:      cfg.SocketPath + ".pid",
		lastActivity: time.Now(),
		shutdownCh:   make(chan struct{}),
	}
}

// Start binds the IPC listener and serves requests until ctx is canceled, shutdown is requested, or idle timeout expires.
func (s *Server) Start(ctx context.Context) error {
	lock, err := acquireLock(s.lockPath)
	if err != nil {
		return err
	}
	s.lock = lock
	defer s.cleanup()

	if err := writePIDFile(s.pidPath, os.Getpid()); err != nil {
		return fmt.Errorf("write pid file: %w", err)
	}

	ln, err := listenIPC(s.cfg.SocketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.SocketPath, err)
	}
	s.ln = ln
	s.logger.Info("daemon listening", "socket", s.cfg.SocketPath, "pid", os.Getpid())

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	go func() {
		select {
		case <-runCtx.Done():
			s.Shutdown()
		case <-s.shutdownCh:
			cancelRun()
		}
	}()

	if s.cfg.IdleTimeout > 0 {
		go s.idleWatchdog(runCtx)
	}

	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.shutdownCh:
				wg.Wait()
				return nil
			default:
				if errors.Is(err, net.ErrClosed) {
					wg.Wait()
					return nil
				}
				return err
			}
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			s.handleConn(runCtx, c)
		}(conn)
	}
}

// Shutdown signals the daemon server to stop accepting new connections and clean up.
func (s *Server) Shutdown() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
		if s.ln != nil {
			_ = s.ln.Close()
		}
	})
}

func (s *Server) cleanup() {
	s.connMu.Lock()
	if s.cdpClient != nil {
		_ = s.cdpClient.Close()
		s.cdpClient = nil
	}
	if s.endpoint != nil && s.endpoint.Close != nil {
		_ = s.endpoint.Close()
	}
	s.endpoint = nil
	s.harness = nil
	s.connMu.Unlock()

	if s.ln != nil {
		_ = s.ln.Close()
	}
	_ = os.Remove(s.cfg.SocketPath)
	_ = os.Remove(s.pidPath)
	if s.lock != nil {
		s.lock.release()
	}
}

func (s *Server) idleWatchdog(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.connMu.Lock()
			idle := time.Since(s.lastActivity)
			s.connMu.Unlock()
			if idle >= s.cfg.IdleTimeout {
				s.logger.Info("daemon idle timeout reached", "idle", idle)
				s.Shutdown()
				return
			}
		}
	}
}

func (s *Server) touch() {
	s.connMu.Lock()
	s.lastActivity = time.Now()
	s.connMu.Unlock()
}

func (s *Server) ensureHarness(ctx context.Context) (*harness.Harness, error) {
	s.connMu.Lock()
	if s.cdpClient != nil && s.harness != nil {
		select {
		case <-s.cdpClient.Done():
			_ = s.cdpClient.Close()
			s.cdpClient = nil
			s.harness = nil
			if s.endpoint != nil && s.endpoint.Close != nil {
				_ = s.endpoint.Close()
			}
			s.endpoint = nil
		default:
			h := s.harness
			s.connMu.Unlock()
			return h, nil
		}
	}
	s.connMu.Unlock()

	ep, err := s.cfg.DiscoverFunc(ctx, s.cfg.Chrome)
	if err != nil {
		return nil, err
	}
	client, err := cdp.Dial(ctx, ep.WebSocketURL, cdp.WithLogger(s.logger))
	if err != nil {
		if ep.Close != nil {
			_ = ep.Close()
		}
		return nil, err
	}
	h := harness.New(client)

	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.cdpClient != nil && s.harness != nil {
		select {
		case <-s.cdpClient.Done():
		default:
			_ = client.Close()
			if ep.Close != nil {
				_ = ep.Close()
			}
			return s.harness, nil
		}
	}
	s.endpoint = ep
	s.cdpClient = client
	s.harness = h
	return h, nil
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 32<<20)
	var writeMu sync.Mutex

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			s.writeResp(conn, &writeMu, Response{
				Error: &RPCError{Code: -32700, Message: fmt.Sprintf("invalid JSON: %v", err)},
			})
			continue
		}

		s.touch()
		res, rpcErr := s.dispatch(ctx, req)
		resp := Response{ID: req.ID, Error: rpcErr}
		if rpcErr == nil {
			if res == nil {
				resp.Result = json.RawMessage("{}")
			} else {
				b, err := json.Marshal(res)
				if err != nil {
					resp.Error = &RPCError{Code: -32603, Message: err.Error()}
				} else {
					resp.Result = b
				}
			}
		}
		s.writeResp(conn, &writeMu, resp)
		if req.Method == "shutdown" {
			go s.Shutdown()
			return
		}
	}
}

func (s *Server) writeResp(conn net.Conn, mu *sync.Mutex, resp Response) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	b = append(b, '\n')
	mu.Lock()
	defer mu.Unlock()
	_, _ = conn.Write(b)
}

func (s *Server) dispatch(ctx context.Context, req Request) (any, *RPCError) {
	switch req.Method {
	case "health":
		return map[string]any{"ok": true, "pid": os.Getpid()}, nil
	case "status":
		return s.status(), nil
	case "shutdown":
		return map[string]any{"ok": true}, nil
	}

	h, err := s.ensureHarness(ctx)
	if err != nil {
		return nil, &RPCError{Code: -32001, Message: err.Error()}
	}

	switch req.Method {
	case "tabs.list":
		tabs, err := h.ListTabs(ctx)
		return tabs, wrapErr(err)
	case "tabs.new":
		var p URLParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		tab, callErr := h.NewTab(ctx, p.URL)
		return tab, wrapErr(callErr)
	case "tabs.switch":
		var p TargetIDParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		tab, callErr := h.SwitchTab(ctx, p.TargetID)
		return tab, wrapErr(callErr)
	case "tabs.close":
		var p TargetIDParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, wrapErr(h.CloseTab(ctx, p.TargetID))
	case "page.goto":
		var p URLParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		info, callErr := h.Goto(ctx, p.URL, p.WaitLoad)
		return info, wrapErr(callErr)
	case "page.info":
		info, callErr := h.PageInfo(ctx)
		return info, wrapErr(callErr)
	case "page.eval":
		var p EvalParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		raw, callErr := h.Eval(ctx, p.Expression)
		if callErr != nil {
			return nil, wrapErr(callErr)
		}
		return map[string]any{"value": raw}, nil
	case "page.fetch":
		var p BrowserFetchParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		res, callErr := h.BrowserFetch(ctx, p.URL, p.Method, p.Headers, p.Body)
		return res, wrapErr(callErr)
	case "page.screenshot":
		var p ScreenshotParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		raw, mimeType, callErr := h.Screenshot(ctx, harness.ScreenshotOptions{
			Format:   p.Format,
			Quality:  p.Quality,
			FullPage: p.FullPage,
			MaxWidth: p.MaxWidth,
		})
		if callErr != nil {
			return nil, wrapErr(callErr)
		}
		return ScreenshotResult{
			DataBase64: base64.StdEncoding.EncodeToString(raw),
			MIMEType:   mimeType,
		}, nil
	case "input.click":
		var p ClickParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		if p.Selector != "" {
			return map[string]any{"ok": true}, wrapErr(h.ClickSelector(ctx, p.Selector))
		}
		if p.X == nil || p.Y == nil {
			return nil, &RPCError{Code: -32602, Message: "click requires selector or x and y"}
		}
		return map[string]any{"ok": true}, wrapErr(h.ClickPoint(ctx, *p.X, *p.Y))
	case "input.type":
		var p TypeParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, wrapErr(h.Type(ctx, p.Text))
	case "input.fill":
		var p FillParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, wrapErr(h.Fill(ctx, p.Selector, p.Text, p.Clear))
	case "input.key":
		var p KeyParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, wrapErr(h.PressKey(ctx, p.Key))
	case "input.scroll":
		var p ScrollParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		res, callErr := h.ScrollInfo(ctx, p.DeltaX, p.DeltaY)
		return res, wrapErr(callErr)
	case "cdp.send":
		var p CDPSendParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		var paramsAny any
		if len(p.Params) > 0 && string(p.Params) != "null" {
			paramsAny = p.Params
		}
		raw, callErr := h.CDP(ctx, p.TargetID, p.Method, paramsAny)
		if callErr != nil {
			return nil, wrapErr(callErr)
		}
		return map[string]any{"result": raw}, nil
	case "jev.run":
		var p JevRunParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		decisionClient, err := jev.NewDecisionClient(jev.DecisionClientConfig{
			Provider: p.Provider,
			BaseURL:  p.SystemOne,
			Model:    p.Model,
		})
		if err != nil {
			return nil, &RPCError{Code: -32002, Message: err.Error()}
		}
		var textGen jev.TextGenerator
		if tg, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{
			BaseURL: p.TextBaseURL,
			Model:   p.TextModel,
		}); err == nil {
			textGen = tg
		}
		agent := jev.NewAgent(h, decisionClient, textGen, jev.AgentConfig{
			MaxSteps: p.MaxSteps,
		})
		res, callErr := agent.Run(ctx, p.Task, p.StartURL)
		return res, wrapErr(callErr)
	default:
		return nil, &RPCError{Code: -32601, Message: fmt.Sprintf("unknown method %q", req.Method)}
	}
}

func (s *Server) status() StatusInfo {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	info := StatusInfo{
		PID:           os.Getpid(),
		SocketPath:    s.cfg.SocketPath,
		UptimeSeconds: int64(time.Since(s.startedAt).Seconds()),
	}
	if s.cdpClient != nil {
		select {
		case <-s.cdpClient.Done():
		default:
			info.Connected = true
		}
	}
	if s.endpoint != nil {
		info.ChromeURL = cdp.SanitizeURL(s.endpoint.WebSocketURL)
		info.ChromeSource = s.endpoint.Source
	}
	if s.harness != nil {
		info.ActiveTargetID = string(s.harness.ActiveTargetID())
	}
	return info
}

func decodeParams(raw json.RawMessage, dst any) *RPCError {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return &RPCError{Code: -32602, Message: fmt.Sprintf("invalid params: %v", err)}
	}
	return nil
}

func wrapErr(err error) *RPCError {
	if err == nil {
		return nil
	}
	return &RPCError{Code: -32000, Message: err.Error()}
}
