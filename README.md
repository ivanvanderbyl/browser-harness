# browser-harness (Go)

A single-binary Go port of [`cdp-use`](https://github.com/browser-use/cdp-use), [`browser-harness`](https://github.com/browser-use/browser-harness), and [`jev-ultrafast`](https://github.com/browser-use/jev-ultrafast).

## Architecture

```text
Layer 3: pkg/jev               (jev-ultrafast port, stdlib net/http)
  • Atomic visible/unoccluded DOM control table (snapshot.js) — zero screenshots
  • TypeSafe System One HTTP/2 client (choice / noul / score)
  • On-demand OpenAI-compatible TextGenerator (called only on TYPE_TEXT)
  • Pre-action freshness/occlusion guards & loop detection

Layer 2: pkg/harness + internal/{chrome,daemon,mcpserver}  (browser-harness port)
  • OS Chrome/Chromium discovery (DevToolsActivePort + TCP probe, --cdp-url, --launch)
  • Persistent local Unix-socket daemon holding a single live CDP WebSocket
  • Lean primitives: tabs, goto, page-info, eval, click, type, fill, key, scroll, screenshot
  • CLI (`browser-harness`) + stdio MCP server (`browser-harness mcp`)

Layer 1: pkg/cdp               (cdp-use port)
  • Multiplexed WebSocket JSON-RPC 2.0 client (coder/websocket)
  • Typed cdproto commands & iter.Seq2 events (chromedp/cdproto) + SendRaw escape hatch
  • Flat-session routing (sessionId)
```

## Installation

```bash
go install github.com/ivanvanderbyl/browser-harness/cmd/browser-harness@latest
```

Or build from source:

```bash
go build -o ./bin/browser-harness ./cmd/browser-harness
```

## Connect to Your Real Chrome Browser

1. Open `chrome://inspect/#remote-debugging` in Chrome and enable remote debugging.
2. Verify discovery:
   ```bash
   browser-harness daemon doctor
   ```

## CLI Examples

```bash
# Manage tabs & navigate
browser-harness tabs list
browser-harness goto https://news.ycombinator.com
browser-harness page-info

# Interact & inspect
browser-harness click --selector "a.morelink"
browser-harness js "document.title"
browser-harness screenshot --out page.png --max-width 1280

# Raw CDP escape hatch
browser-harness cdp Page.reload '{"ignoreCache":true}'
```

## Jev Ultrafast Agent

Supports both **Vercel AI Gateway** (`https://ai-gateway.vercel.sh/v1/decisions` or `/typesafe/v1/systemone`) and direct **TypeSafe AI** (`https://api.typesafe.ai/v1/systemone`).

### Option A: Vercel AI Gateway (recommended)

```bash
export AI_GATEWAY_API_KEY="..."           # or VERCEL_API_KEY
# Uses https://ai-gateway.vercel.sh/v1/decisions (typesafe-ai/jev)
# and https://ai-gateway.vercel.sh/v1/chat/completions (openai/gpt-4o-mini) automatically.

browser-harness jev --url https://www.google.com/travel/flights "Search flights from Zurich to London"
```

### Option B: Direct TypeSafe AI + OpenAI

```bash
export TYPESAFE_API_KEY="ts_..."
export TEXT_MODEL_API_KEY="sk-..."         # or OPENAI_API_KEY
# Optional overrides:
# export TYPESAFE_BASE_URL="https://api.us.typesafe.ai/v1/systemone"
# export TYPESAFE_MODEL="jev-latest"
# export TEXT_MODEL_BASE_URL="https://api.openai.com/v1"
# export TEXT_MODEL="gpt-4o-mini"

browser-harness jev --provider typesafe --url https://www.google.com/travel/flights "Search flights from Zurich to London"
```

## MCP Server Configuration

Add to Claude Code, Cursor, or any MCP client:

```json
{
  "mcpServers": {
    "browser-harness": {
      "command": "browser-harness",
      "args": ["mcp"]
    }
  }
}
```

Exposed MCP tools: `browser_tabs`, `browser_goto`, `browser_page_info`, `browser_click`, `browser_type`, `browser_press_key`, `browser_scroll`, `browser_js`, `browser_screenshot`, `browser_cdp`, `browser_jev_run`.

## License

MIT
