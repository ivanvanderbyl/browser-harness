package chrome

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ivanvanderbyl/browser-harness/pkg/cdp"
)

// Config controls how Chrome/Chromium is located or launched.
type Config struct {
	CDPURL     string
	Port       int
	ProfileDir string
	Binary     string
	Launch     bool
	Headless   bool
}

// Endpoint describes a resolved Chrome CDP WebSocket endpoint.
type Endpoint struct {
	WebSocketURL string
	Source       string
	ProfileDir   string
	Close        func() error
}

// Diagnostic summarizes a single discovery candidate checked by Doctor.
type Diagnostic struct {
	Source  string `json:"source"`
	Path    string `json:"path,omitempty"`
	Status  string `json:"status"`
	Details string `json:"details,omitempty"`
}

// DoctorReport describes the Chrome remote-debugging environment.
type DoctorReport struct {
	Binary     string       `json:"binary,omitempty"`
	Endpoint   string       `json:"endpoint,omitempty"`
	Source     string       `json:"source,omitempty"`
	Candidates []Diagnostic `json:"candidates"`
}

var devToolsListeningRe = regexp.MustCompile(`DevTools listening on (ws://[^\s]+)`)

// Discover locates a running Chrome instance or launches one if cfg.Launch is true.
func Discover(ctx context.Context, cfg Config) (*Endpoint, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	// 1. Explicit CDP URL (flag or env).
	cdpURL := strings.TrimSpace(cfg.CDPURL)
	source := "flag:--cdp-url"
	if cdpURL == "" {
		if envURL := strings.TrimSpace(os.Getenv("BROWSER_HARNESS_CDP_URL")); envURL != "" {
			cdpURL = envURL
			source = "env:BROWSER_HARNESS_CDP_URL"
		}
	}
	if cdpURL != "" {
		wsURL, err := cdp.ResolveWebSocketURL(ctx, cdpURL)
		if err != nil {
			return nil, fmt.Errorf("resolve %s (%s): %w", source, cdp.SanitizeURL(cdpURL), err)
		}
		return &Endpoint{WebSocketURL: wsURL, Source: source}, nil
	}

	// 2. Explicit port (flag or env).
	port := cfg.Port
	portSource := "flag:--port"
	if port <= 0 {
		if rawPort := strings.TrimSpace(os.Getenv("BROWSER_HARNESS_PORT")); rawPort != "" {
			p, err := strconv.Atoi(rawPort)
			if err != nil || p <= 0 || p > 65535 {
				return nil, fmt.Errorf("invalid BROWSER_HARNESS_PORT %q", rawPort)
			}
			port = p
			portSource = "env:BROWSER_HARNESS_PORT"
		}
	}
	if port > 0 {
		wsURL, err := cdp.ResolveWebSocketURL(ctx, fmt.Sprintf("http://127.0.0.1:%d", port))
		if err != nil {
			return nil, fmt.Errorf("probe %s (%d): %w", portSource, port, err)
		}
		return &Endpoint{WebSocketURL: wsURL, Source: portSource}, nil
	}

	// 3. DevToolsActivePort in explicit or default profile dirs.
	for _, dir := range candidateProfileDirs(cfg.ProfileDir) {
		activePortPath := filepath.Join(dir, "DevToolsActivePort")
		wsURL, err := probeDevToolsActivePort(activePortPath)
		if err == nil {
			return &Endpoint{
				WebSocketURL: wsURL,
				Source:       "DevToolsActivePort",
				ProfileDir:   dir,
			}, nil
		}
	}

	// 4. Fallback HTTP probe on standard port 9222.
	if wsURL, err := cdp.ResolveWebSocketURL(ctx, "http://127.0.0.1:9222"); err == nil {
		return &Endpoint{WebSocketURL: wsURL, Source: "http://127.0.0.1:9222"}, nil
	}

	// 5. Optional browser launch.
	if cfg.Launch {
		return launchChrome(ctx, cfg)
	}

	return nil, errors.New(
		"no live Chrome DevTools endpoint found.\n" +
			"To attach to your running Chrome browser:\n" +
			"  1. Open chrome://inspect/#remote-debugging in Chrome and enable remote debugging.\n" +
			"  2. Or start Chrome with --remote-debugging-port=9222.\n" +
			"  3. Or pass --cdp-url / --port / --launch.",
	)
}

// Doctor inspects available Chrome binaries and remote-debugging candidates.
func Doctor(ctx context.Context, cfg Config) DoctorReport {
	report := DoctorReport{}
	if bin, err := FindBinary(cfg.Binary); err == nil {
		report.Binary = bin
	}

	for _, dir := range candidateProfileDirs(cfg.ProfileDir) {
		p := filepath.Join(dir, "DevToolsActivePort")
		diag := Diagnostic{Source: "DevToolsActivePort", Path: p}
		data, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				diag.Status = "missing"
			} else {
				diag.Status = "error"
				diag.Details = err.Error()
			}
			report.Candidates = append(report.Candidates, diag)
			continue
		}
		port, wsPath, err := ParseDevToolsActivePort(data)
		if err != nil {
			diag.Status = "invalid"
			diag.Details = err.Error()
			report.Candidates = append(report.Candidates, diag)
			continue
		}
		if err := checkTCPPort(port); err != nil {
			diag.Status = "stale"
			diag.Details = fmt.Sprintf("port %d unreachable: %v", port, err)
			report.Candidates = append(report.Candidates, diag)
			continue
		}
		diag.Status = "live"
		diag.Details = fmt.Sprintf("ws://127.0.0.1:%d%s", port, wsPath)
		report.Candidates = append(report.Candidates, diag)
		if report.Endpoint == "" {
			report.Endpoint = diag.Details
			report.Source = "DevToolsActivePort"
		}
	}

	diag9222 := Diagnostic{Source: "http://127.0.0.1:9222/json/version"}
	if wsURL, err := cdp.ResolveWebSocketURL(ctx, "http://127.0.0.1:9222"); err == nil {
		diag9222.Status = "live"
		diag9222.Details = wsURL
		if report.Endpoint == "" {
			report.Endpoint = wsURL
			report.Source = "http://127.0.0.1:9222"
		}
	} else {
		diag9222.Status = "unreachable"
		diag9222.Details = err.Error()
	}
	report.Candidates = append(report.Candidates, diag9222)
	return report
}

// ParseDevToolsActivePort parses Chrome's DevToolsActivePort file (line 1: port, line 2: ws path).
func ParseDevToolsActivePort(data []byte) (int, string, error) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) < 2 {
		return 0, "", fmt.Errorf("expected at least 2 lines, got %d", len(lines))
	}
	portStr := strings.TrimSpace(lines[0])
	wsPath := strings.TrimSpace(lines[1])
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return 0, "", fmt.Errorf("invalid port %q", portStr)
	}
	if wsPath == "" || !strings.HasPrefix(wsPath, "/") {
		return 0, "", fmt.Errorf("invalid WebSocket path %q", wsPath)
	}
	return port, wsPath, nil
}

func probeDevToolsActivePort(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	port, wsPath, err := ParseDevToolsActivePort(data)
	if err != nil {
		return "", err
	}
	if err := checkTCPPort(port); err != nil {
		return "", err
	}
	return fmt.Sprintf("ws://127.0.0.1:%d%s", port, wsPath), nil
}

func checkTCPPort(port int) error {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

func candidateProfileDirs(explicit string) []string {
	var dirs []string
	if strings.TrimSpace(explicit) != "" {
		dirs = append(dirs, explicit)
	}
	if envDir := strings.TrimSpace(os.Getenv("BROWSER_HARNESS_PROFILE_DIR")); envDir != "" {
		dirs = append(dirs, envDir)
	}
	dirs = append(dirs, DefaultProfileDirs()...)

	seen := make(map[string]struct{}, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	return out
}

// DefaultProfileDirs returns standard Chromium-family user data directories for the current OS.
func DefaultProfileDirs() []string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		if home == "" {
			return nil
		}
		base := filepath.Join(home, "Library", "Application Support")
		return []string{
			filepath.Join(base, "Google", "Chrome"),
			filepath.Join(base, "Google", "Chrome Beta"),
			filepath.Join(base, "Google", "Chrome Canary"),
			filepath.Join(base, "Chromium"),
			filepath.Join(base, "BraveSoftware", "Brave-Browser"),
			filepath.Join(base, "Microsoft Edge"),
		}
	case "windows":
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" && home != "" {
			localAppData = filepath.Join(home, "AppData", "Local")
		}
		if localAppData == "" {
			return nil
		}
		return []string{
			filepath.Join(localAppData, "Google", "Chrome", "User Data"),
			filepath.Join(localAppData, "Google", "Chrome Beta", "User Data"),
			filepath.Join(localAppData, "Chromium", "User Data"),
			filepath.Join(localAppData, "BraveSoftware", "Brave-Browser", "User Data"),
			filepath.Join(localAppData, "Microsoft", "Edge", "User Data"),
		}
	default:
		configHome := os.Getenv("XDG_CONFIG_HOME")
		if configHome == "" && home != "" {
			configHome = filepath.Join(home, ".config")
		}
		if configHome == "" {
			return nil
		}
		return []string{
			filepath.Join(configHome, "google-chrome"),
			filepath.Join(configHome, "google-chrome-beta"),
			filepath.Join(configHome, "chromium"),
			filepath.Join(configHome, "BraveSoftware", "Brave-Browser"),
			filepath.Join(configHome, "microsoft-edge"),
		}
	}
}

// FindBinary locates a Chrome or Chromium executable on the host.
func FindBinary(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		if _, err := os.Stat(explicit); err == nil {
			return explicit, nil
		}
		if lp, err := exec.LookPath(explicit); err == nil {
			return lp, nil
		}
		return "", fmt.Errorf("chrome binary not found at %q", explicit)
	}
	if envBin := strings.TrimSpace(os.Getenv("BROWSER_HARNESS_CHROME")); envBin != "" {
		if _, err := os.Stat(envBin); err == nil {
			return envBin, nil
		}
		if lp, err := exec.LookPath(envBin); err == nil {
			return lp, nil
		}
	}

	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	case "windows":
		for _, root := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("PROGRAMFILES(X86)"), os.Getenv("LOCALAPPDATA")} {
			if root == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(root, "Chromium", "Application", "chrome.exe"),
				filepath.Join(root, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
				filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
	default:
		candidates = []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"brave-browser",
			"microsoft-edge",
		}
	}

	for _, c := range candidates {
		if strings.ContainsRune(c, os.PathSeparator) {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				return c, nil
			}
			continue
		}
		if lp, err := exec.LookPath(c); err == nil {
			return lp, nil
		}
	}
	return "", errors.New("no Chrome/Chromium binary found (set --chrome-binary or BROWSER_HARNESS_CHROME)")
}

func launchChrome(ctx context.Context, cfg Config) (*Endpoint, error) {
	bin, err := FindBinary(cfg.Binary)
	if err != nil {
		return nil, err
	}

	profileDir := cfg.ProfileDir
	tempProfile := false
	if profileDir == "" {
		tmp, err := os.MkdirTemp("", "browser-harness-profile-*")
		if err != nil {
			return nil, fmt.Errorf("create temp profile: %w", err)
		}
		profileDir = tmp
		tempProfile = true
	} else if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return nil, fmt.Errorf("create profile dir %s: %w", profileDir, err)
	}

	args := []string{
		"--remote-debugging-port=0",
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
	}
	if cfg.Headless {
		args = append(args, "--headless=new", "--disable-gpu")
	}
	args = append(args, "about:blank")

	cmd := exec.Command(bin, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		if tempProfile {
			_ = os.RemoveAll(profileDir)
		}
		return nil, err
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		if tempProfile {
			_ = os.RemoveAll(profileDir)
		}
		return nil, fmt.Errorf("launch chrome: %w", err)
	}

	wsCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if m := devToolsListeningRe.FindStringSubmatch(line); len(m) == 2 {
				select {
				case wsCh <- m[1]:
				default:
				}
			}
		}
	}()

	activePortPath := filepath.Join(profileDir, "DevToolsActivePort")
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	var wsURL string
	for wsURL == "" {
		select {
		case u := <-wsCh:
			wsURL = u
		case <-ticker.C:
			if u, err := probeDevToolsActivePort(activePortPath); err == nil {
				wsURL = u
			}
		case <-waitCtx.Done():
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if tempProfile {
				_ = os.RemoveAll(profileDir)
			}
			return nil, fmt.Errorf("timed out waiting for Chrome DevTools endpoint: %w", waitCtx.Err())
		}
	}

	return &Endpoint{
		WebSocketURL: wsURL,
		Source:       "launched",
		ProfileDir:   profileDir,
		Close: func() error {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			if tempProfile {
				_ = os.RemoveAll(profileDir)
			}
			return nil
		},
	}, nil
}
