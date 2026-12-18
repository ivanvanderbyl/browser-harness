package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ivanvanderbyl/browser-harness/internal/chrome"
	"github.com/ivanvanderbyl/browser-harness/internal/daemon"
	"github.com/ivanvanderbyl/browser-harness/internal/mcpserver"
	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
	"github.com/ivanvanderbyl/browser-harness/pkg/harness"
	"github.com/ivanvanderbyl/browser-harness/pkg/jev"
)

//go:embed SKILL.md
var skillMarkdown string

var version = "0.1.0"

type globalOpts struct {
	socketPath string
	cdpURL     string
	port       int
	profileDir string
	chromeBin  string
	direct     bool
	launch     bool
	headless   bool
	jsonOut    bool
}

func (g globalOpts) chromeConfig() chrome.Config {
	return chrome.Config{
		CDPURL:     g.cdpURL,
		Port:       g.port,
		ProfileDir: g.profileDir,
		Binary:     g.chromeBin,
		Launch:     g.launch,
		Headless:   g.headless,
	}
}

func (g globalOpts) ensureOpts() daemon.EnsureOptions {
	sock := g.socketPath
	if sock == "" {
		sock = daemon.DefaultSocketPath()
	}
	return daemon.EnsureOptions{
		SocketPath: sock,
		Chrome:     g.chromeConfig(),
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	var g globalOpts
	fs := flag.NewFlagSet("browser-harness", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&g.socketPath, "socket", "", "Daemon IPC socket path")
	fs.StringVar(&g.cdpURL, "cdp-url", "", "Explicit Chrome DevTools ws:// or http:// URL")
	fs.IntVar(&g.port, "port", 0, "Explicit Chrome remote debugging port")
	fs.StringVar(&g.profileDir, "profile-dir", "", "Chrome profile directory")
	fs.StringVar(&g.chromeBin, "chrome-binary", "", "Path to Chrome/Chromium binary")
	fs.BoolVar(&g.direct, "direct", false, "Connect directly to Chrome without background daemon")
	fs.BoolVar(&g.launch, "launch", false, "Launch Chrome if no live remote debugging endpoint is found")
	fs.BoolVar(&g.headless, "headless", false, "Use --headless=new when --launch is enabled")
	fs.BoolVar(&g.jsonOut, "json", false, "Force JSON output")
	fs.Usage = printUsage

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		printUsage()
		return nil
	}

	ctx := context.Background()
	sub := rest[0]
	subArgs := rest[1:]

	switch sub {
	case "version", "-v", "--version":
		if g.jsonOut {
			return printJSON(map[string]string{"version": version})
		}
		fmt.Printf("browser-harness %s\n", version)
		return nil
	case "skill":
		fmt.Print(skillMarkdown)
		return nil
	case "help", "-h", "--help":
		printUsage()
		return nil
	case "mcp":
		logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
		slog.SetDefault(logger)
		sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		backend := mcpserver.NewLazyDaemonBackend(g.ensureOpts())
		defer backend.Close()
		return mcpserver.ServeStdio(sigCtx, backend, version)
	case "daemon":
		return runDaemonCmd(ctx, g, subArgs)
	case "tabs":
		return runTabsCmd(ctx, g, subArgs)
	case "goto":
		return runGotoCmd(ctx, g, subArgs)
	case "page-info":
		return runPageInfoCmd(ctx, g)
	case "click":
		return runClickCmd(ctx, g, subArgs)
	case "type":
		return runTypeCmd(ctx, g, subArgs)
	case "key":
		return runKeyCmd(ctx, g, subArgs)
	case "scroll":
		return runScrollCmd(ctx, g, subArgs)
	case "js":
		return runJSCmd(ctx, g, subArgs)
	case "screenshot":
		return runScreenshotCmd(ctx, g, subArgs)
	case "cdp":
		return runCDPCmd(ctx, g, subArgs)
	case "jev":
		return runJevCmd(ctx, g, subArgs)
	default:
		return fmt.Errorf("unknown subcommand %q (run 'browser-harness help')", sub)
	}
}

func runDaemonCmd(ctx context.Context, g globalOpts, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: browser-harness daemon <start|stop|status|restart|doctor>")
	}
	sock := g.ensureOpts().SocketPath
	switch args[0] {
	case "start":
		fs := flag.NewFlagSet("daemon start", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		var fg bool
		var idleTimeout time.Duration
		fs.BoolVar(&fg, "foreground", false, "Run daemon in foreground")
		fs.DurationVar(&idleTimeout, "idle-timeout", 30*time.Minute, "Idle shutdown timeout (0 disables)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fg {
			sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
			logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
			srv := daemon.NewServer(daemon.ServerConfig{
				SocketPath:  sock,
				Chrome:      g.chromeConfig(),
				IdleTimeout: idleTimeout,
				Logger:      logger,
			})
			return srv.Start(sigCtx)
		}
		cli, err := daemon.EnsureRunning(ctx, g.ensureOpts())
		if err != nil {
			return err
		}
		defer cli.Close()
		var status daemon.StatusInfo
		if err := cli.Call(ctx, "status", nil, &status); err != nil {
			return err
		}
		return printJSON(status)

	case "status":
		cli, err := daemon.Dial(ctx, sock)
		if err != nil {
			return fmt.Errorf("daemon not running at %s: %w", sock, err)
		}
		defer cli.Close()
		var status daemon.StatusInfo
		if err := cli.Call(ctx, "status", nil, &status); err != nil {
			return err
		}
		return printJSON(status)

	case "stop":
		cli, err := daemon.Dial(ctx, sock)
		if err != nil {
			return fmt.Errorf("daemon not running at %s: %w", sock, err)
		}
		defer cli.Close()
		if err := cli.Call(ctx, "shutdown", nil, nil); err != nil {
			return err
		}
		return printJSON(map[string]any{"stopped": true, "socketPath": sock})

	case "restart":
		if cli, err := daemon.Dial(ctx, sock); err == nil {
			_ = cli.Call(ctx, "shutdown", nil, nil)
			_ = cli.Close()
			time.Sleep(100 * time.Millisecond)
		}
		cli, err := daemon.EnsureRunning(ctx, g.ensureOpts())
		if err != nil {
			return err
		}
		defer cli.Close()
		var status daemon.StatusInfo
		if err := cli.Call(ctx, "status", nil, &status); err != nil {
			return err
		}
		return printJSON(status)

	case "doctor":
		report := chrome.Doctor(ctx, g.chromeConfig())
		return printJSON(report)

	default:
		return fmt.Errorf("unknown daemon subcommand %q", args[0])
	}
}

func runTabsCmd(ctx context.Context, g globalOpts, args []string) error {
	action := "list"
	var rest []string
	if len(args) > 0 {
		action = args[0]
		rest = args[1:]
	}

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			switch action {
			case "list":
				tabs, err := h.ListTabs(ctx)
				if err != nil {
					return err
				}
				return printJSON(tabs)
			case "new":
				u := ""
				if len(rest) > 0 {
					u = rest[0]
				}
				tab, err := h.NewTab(ctx, u)
				if err != nil {
					return err
				}
				return printJSON(tab)
			case "switch":
				if len(rest) == 0 {
					return errors.New("usage: browser-harness tabs switch <target-id>")
				}
				tab, err := h.SwitchTab(ctx, rest[0])
				if err != nil {
					return err
				}
				return printJSON(tab)
			case "close":
				tid := ""
				if len(rest) > 0 {
					tid = rest[0]
				}
				if err := h.CloseTab(ctx, tid); err != nil {
					return err
				}
				return printJSON(map[string]any{"ok": true})
			default:
				return fmt.Errorf("unknown tabs action %q", action)
			}
		})
	}

	cli, err := daemon.EnsureRunning(ctx, g.ensureOpts())
	if err != nil {
		return err
	}
	defer cli.Close()

	switch action {
	case "list":
		var tabs []harness.TabInfo
		if err := cli.Call(ctx, "tabs.list", nil, &tabs); err != nil {
			return err
		}
		return printJSON(tabs)
	case "new":
		u := ""
		if len(rest) > 0 {
			u = rest[0]
		}
		var tab harness.TabInfo
		if err := cli.Call(ctx, "tabs.new", daemon.URLParams{URL: u}, &tab); err != nil {
			return err
		}
		return printJSON(tab)
	case "switch":
		if len(rest) == 0 {
			return errors.New("usage: browser-harness tabs switch <target-id>")
		}
		var tab harness.TabInfo
		if err := cli.Call(ctx, "tabs.switch", daemon.TargetIDParams{TargetID: rest[0]}, &tab); err != nil {
			return err
		}
		return printJSON(tab)
	case "close":
		tid := ""
		if len(rest) > 0 {
			tid = rest[0]
		}
		var res map[string]any
		if err := cli.Call(ctx, "tabs.close", daemon.TargetIDParams{TargetID: tid}, &res); err != nil {
			return err
		}
		return printJSON(res)
	default:
		return fmt.Errorf("unknown tabs action %q", action)
	}
}

func runGotoCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("goto", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var noWait bool
	fs.BoolVar(&noWait, "no-wait", false, "Do not wait for Page.loadEventFired")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: browser-harness goto [--no-wait] <url>")
	}
	u := fs.Arg(0)

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			info, err := h.Goto(ctx, u, !noWait)
			if err != nil {
				return err
			}
			return printJSON(info)
		})
	}
	var info harness.PageInfo
	if err := callDaemon(ctx, g, "page.goto", daemon.URLParams{URL: u, WaitLoad: !noWait}, &info); err != nil {
		return err
	}
	return printJSON(info)
}

func runPageInfoCmd(ctx context.Context, g globalOpts) error {
	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			info, err := h.PageInfo(ctx)
			if err != nil {
				return err
			}
			return printJSON(info)
		})
	}
	var info harness.PageInfo
	if err := callDaemon(ctx, g, "page.info", nil, &info); err != nil {
		return err
	}
	return printJSON(info)
}

func runClickCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("click", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var selector string
	var x, y float64
	var hasX, hasY bool
	fs.StringVar(&selector, "selector", "", "CSS selector to click")
	fs.Func("x", "Viewport X coordinate", func(s string) error {
		v, err := strconv.ParseFloat(s, 64)
		x = v
		hasX = true
		return err
	})
	fs.Func("y", "Viewport Y coordinate", func(s string) error {
		v, err := strconv.ParseFloat(s, 64)
		y = v
		hasY = true
		return err
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if selector == "" && fs.NArg() > 0 && !hasX {
		selector = fs.Arg(0)
	}
	if selector == "" && (!hasX || !hasY) {
		return errors.New("usage: browser-harness click --selector <css> | --x <n> --y <n>")
	}

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			var err error
			if selector != "" {
				err = h.ClickSelector(ctx, selector)
			} else {
				err = h.ClickPoint(ctx, x, y)
			}
			if err != nil {
				return err
			}
			return printJSON(map[string]any{"ok": true})
		})
	}
	params := daemon.ClickParams{Selector: selector}
	if hasX && hasY {
		params.X = &x
		params.Y = &y
	}
	var res map[string]any
	if err := callDaemon(ctx, g, "input.click", params, &res); err != nil {
		return err
	}
	return printJSON(res)
}

func runTypeCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("type", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var selector string
	var clear, enter bool
	fs.StringVar(&selector, "selector", "", "Optional CSS selector to focus before typing")
	fs.BoolVar(&clear, "clear", false, "Clear existing text first")
	fs.BoolVar(&enter, "enter", false, "Press Enter after typing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: browser-harness type [--selector <css>] [--clear] [--enter] <text>")
	}
	text := strings.Join(fs.Args(), " ")

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			var err error
			if selector != "" {
				err = h.Fill(ctx, selector, text, clear)
			} else {
				err = h.Type(ctx, text)
			}
			if err != nil {
				return err
			}
			if enter {
				if err := h.PressKey(ctx, "Enter"); err != nil {
					return err
				}
			}
			return printJSON(map[string]any{"ok": true})
		})
	}

	var res map[string]any
	if selector != "" {
		if err := callDaemon(ctx, g, "input.fill", daemon.FillParams{Selector: selector, Text: text, Clear: clear}, &res); err != nil {
			return err
		}
	} else {
		if err := callDaemon(ctx, g, "input.type", daemon.TypeParams{Text: text}, &res); err != nil {
			return err
		}
	}
	if enter {
		if err := callDaemon(ctx, g, "input.key", daemon.KeyParams{Key: "Enter"}, &res); err != nil {
			return err
		}
	}
	return printJSON(res)
}

func runKeyCmd(ctx context.Context, g globalOpts, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: browser-harness key <key>")
	}
	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			if err := h.PressKey(ctx, args[0]); err != nil {
				return err
			}
			return printJSON(map[string]any{"ok": true})
		})
	}
	var res map[string]any
	if err := callDaemon(ctx, g, "input.key", daemon.KeyParams{Key: args[0]}, &res); err != nil {
		return err
	}
	return printJSON(res)
}

func runScrollCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("scroll", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var dx, dy float64
	fs.Float64Var(&dx, "dx", 0, "Horizontal delta")
	fs.Float64Var(&dy, "dy", 400, "Vertical delta")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			res, err := h.ScrollInfo(ctx, dx, dy)
			if err != nil {
				return err
			}
			return printJSON(res)
		})
	}
	var res harness.ScrollResult
	if err := callDaemon(ctx, g, "input.scroll", daemon.ScrollParams{DeltaX: dx, DeltaY: dy}, &res); err != nil {
		return err
	}
	return printJSON(res)
}

func runJSCmd(ctx context.Context, g globalOpts, args []string) error {
	var expr string
	if len(args) == 0 || (len(args) == 1 && args[0] == "-") {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		expr = string(b)
	} else {
		expr = strings.Join(args, " ")
	}
	if strings.TrimSpace(expr) == "" {
		return errors.New("usage: browser-harness js <expression>")
	}

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			val, err := h.Eval(ctx, expr)
			if err != nil {
				return err
			}
			fmt.Println(string(val))
			return nil
		})
	}
	var res struct {
		Value json.RawMessage `json:"value"`
	}
	if err := callDaemon(ctx, g, "page.eval", daemon.EvalParams{Expression: expr}, &res); err != nil {
		return err
	}
	fmt.Println(string(res.Value))
	return nil
}

func runScreenshotCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("screenshot", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var outPath, format string
	var quality, maxWidth int
	var fullPage bool
	fs.StringVar(&outPath, "out", "", "Output file path (prints base64 JSON if omitted)")
	fs.StringVar(&format, "format", "png", "Image format: png or jpeg")
	fs.IntVar(&quality, "quality", 85, "JPEG quality 1-100")
	fs.IntVar(&maxWidth, "max-width", 0, "Optional max width downscale")
	fs.BoolVar(&fullPage, "full-page", false, "Capture beyond viewport")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var imgBytes []byte
	var mimeType string

	if g.direct {
		if err := withDirectHarness(ctx, g, func(h *harness.Harness) error {
			b, m, err := h.Screenshot(ctx, harness.ScreenshotOptions{
				Format:   format,
				Quality:  quality,
				FullPage: fullPage,
				MaxWidth: maxWidth,
			})
			imgBytes = b
			mimeType = m
			return err
		}); err != nil {
			return err
		}
	} else {
		var res daemon.ScreenshotResult
		if err := callDaemon(ctx, g, "page.screenshot", daemon.ScreenshotParams{
			Format:   format,
			Quality:  quality,
			FullPage: fullPage,
			MaxWidth: maxWidth,
		}, &res); err != nil {
			return err
		}
		b, err := base64.StdEncoding.DecodeString(res.DataBase64)
		if err != nil {
			return err
		}
		imgBytes = b
		mimeType = res.MIMEType
	}

	if outPath != "" {
		if err := os.WriteFile(outPath, imgBytes, 0o644); err != nil {
			return err
		}
		return printJSON(map[string]any{"path": outPath, "mimeType": mimeType, "bytes": len(imgBytes)})
	}
	return printJSON(map[string]any{
		"mimeType":   mimeType,
		"bytes":      len(imgBytes),
		"dataBase64": base64.StdEncoding.EncodeToString(imgBytes),
	})
}

func runCDPCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("cdp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var targetID string
	fs.StringVar(&targetID, "target", "", "Optional target ID (or 'browser')")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: browser-harness cdp [--target <id>] <Method> [json-params]")
	}
	method := fs.Arg(0)
	var rawParams json.RawMessage
	if fs.NArg() > 1 {
		p := strings.TrimSpace(fs.Arg(1))
		if !json.Valid([]byte(p)) {
			return fmt.Errorf("invalid JSON params: %s", p)
		}
		rawParams = json.RawMessage(p)
	}

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			var p any
			if len(rawParams) > 0 {
				p = rawParams
			}
			res, err := h.CDP(ctx, targetID, method, p)
			if err != nil {
				return err
			}
			fmt.Println(string(res))
			return nil
		})
	}
	var res struct {
		Result json.RawMessage `json:"result"`
	}
	if err := callDaemon(ctx, g, "cdp.send", daemon.CDPSendParams{
		TargetID: targetID,
		Method:   method,
		Params:   rawParams,
	}, &res); err != nil {
		return err
	}
	fmt.Println(string(res.Result))
	return nil
}

func runJevCmd(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("jev", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var startURL, model, provider string
	var maxSteps int
	fs.StringVar(&startURL, "url", "", "Starting URL to navigate to before running")
	fs.StringVar(&provider, "provider", "auto", "Decision provider: auto, vercel, typesafe, or openrouter")
	fs.StringVar(&model, "model", "", "Override Jev model name")
	fs.IntVar(&maxSteps, "max-steps", 30, "Maximum Jev steps")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: browser-harness jev [--url <url>] [--provider auto|vercel|typesafe] [--max-steps 30] <task>")
	}
	task := strings.Join(fs.Args(), " ")

	if g.direct {
		return withDirectHarness(ctx, g, func(h *harness.Harness) error {
			decisionClient, err := jev.NewDecisionClient(jev.DecisionClientConfig{
				Provider: provider,
				Model:    model,
			})
			if err != nil {
				return err
			}
			var textGen jev.TextGenerator
			if tg, err := jev.NewOpenAITextGenerator(jev.OpenAITextConfig{}); err == nil {
				textGen = tg
			}
			agent := jev.NewAgent(h, decisionClient, textGen, jev.AgentConfig{
				MaxSteps: maxSteps,
				OnStep: func(ev jev.StepEvent) {
					if !g.jsonOut {
						fmt.Fprintf(os.Stderr, "[step %d] %s", ev.Step, ev.Operation)
						if ev.TargetLabel != "" {
							fmt.Fprintf(os.Stderr, " %s", ev.TargetLabel)
						}
						if ev.TypedText != "" {
							fmt.Fprintf(os.Stderr, " text=%q", ev.TypedText)
						}
						fmt.Fprintf(os.Stderr, " (%dms: snap=%d decide=%d exec=%d)\n",
							ev.TotalMS, ev.SnapshotMS, ev.DecideMS, ev.ExecuteMS)
					}
				},
			})
			res, err := agent.Run(ctx, task, startURL)
			if err != nil {
				return err
			}
			return printJSON(res)
		})
	}

	var res jev.RunResult
	if err := callDaemon(ctx, g, "jev.run", daemon.JevRunParams{
		Task:     task,
		StartURL: startURL,
		MaxSteps: maxSteps,
		Provider: provider,
		Model:    model,
	}, &res); err != nil {
		return err
	}
	return printJSON(res)
}

func withSlowHint(fn func() error) error {
	done := make(chan struct{})
	go func() {
		t := time.NewTimer(1500 * time.Millisecond)
		defer t.Stop()
		select {
		case <-t.C:
			fmt.Fprintln(os.Stderr, "Waiting for Chrome remote debugging connection (check Chrome for an Allow prompt if enabled via chrome://inspect/#remote-debugging)...")
		case <-done:
		}
	}()
	err := fn()
	close(done)
	return err
}

func withDirectHarness(ctx context.Context, g globalOpts, fn func(*harness.Harness) error) error {
	var ep *chrome.Endpoint
	var client *cdp.Client
	if err := withSlowHint(func() error {
		var err error
		ep, err = chrome.Discover(ctx, g.chromeConfig())
		if err != nil {
			return err
		}
		client, err = cdp.Dial(ctx, ep.WebSocketURL)
		if err != nil {
			if ep.Close != nil {
				_ = ep.Close()
			}
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	if ep.Close != nil {
		defer ep.Close()
	}
	defer client.Close()
	return fn(harness.New(client))
}

func callDaemon(ctx context.Context, g globalOpts, method string, params, dst any) error {
	var cli *daemon.Client
	if err := withSlowHint(func() error {
		var err error
		cli, err = daemon.EnsureRunning(ctx, g.ensureOpts())
		if err != nil {
			return err
		}
		return cli.Call(ctx, method, params, dst)
	}); err != nil {
		if cli != nil {
			_ = cli.Close()
		}
		return err
	}
	return cli.Close()
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `browser-harness %s — Go CDP client, Chrome harness, MCP server, and Jev ultrafast agent

Usage:
  browser-harness [global flags] <subcommand> [args]

Global Flags:
  --socket <path>         Daemon IPC socket path
  --cdp-url <url>         Explicit Chrome DevTools ws:// or http:// URL
  --port <port>           Explicit Chrome remote debugging port
  --profile-dir <dir>     Chrome profile directory
  --chrome-binary <path>  Chrome/Chromium executable path
  --direct                Bypass background daemon and attach directly
  --launch                Launch Chrome if no live endpoint is found
  --headless              Use --headless=new with --launch
  --json                  Force JSON output

Subcommands:
  daemon <start|stop|status|restart|doctor>   Manage persistent Chrome daemon
  tabs [list|new|switch|close]                Manage Chrome tabs
  goto [--no-wait] <url>                      Navigate active tab
  page-info                                   Summarize active page
  click [--selector <css> | --x <n> --y <n>]  Dispatch mouse click
  type [--selector <css>] [--clear] [--enter] Type text
  key <key>                                   Dispatch key press
  scroll [--dx <n>] [--dy <n>]                Scroll viewport
  js <expression | ->                         Evaluate JavaScript
  screenshot [--out <path>]                   Capture screenshot
  cdp [--target <id>] <Method> [json-params]  Execute raw CDP command
  jev [--url <url>] <task>                    Run Jev ultrafast browser agent
  mcp                                         Serve MCP tools over stdio
  skill                                       Print embedded SKILL.md
  version                                     Print version
`, version)
}
