# browser-harness

Control your real, logged-in Chrome browser directly over CDP from the CLI, MCP, or Jev (`jev-ultrafast`).

## When to use

- **Use `curl` / direct HTTP first** for public pages, JSON APIs, or static docs that do not require authentication or JavaScript interaction.
- **Use `browser-harness`** when you need your real logged-in Chrome session, JavaScript rendering, interactive UI workflows, or visual inspection.
- **Use `browser-harness jev "<task>"`** (or MCP `browser_jev_run`) for fast, multi-step UI navigation/form-filling without screenshot loops. When Jev finishes or reports `BLOCKED`, inspect with `page-info` / `js` / `cdp` / `screenshot`.

## Connecting Chrome

1. Open `chrome://inspect/#remote-debugging` in Chrome and allow remote debugging.
2. Verify connectivity:
   ```bash
   browser-harness daemon doctor
   ```

## Core CLI Commands

```bash
# Tab management
browser-harness tabs list
browser-harness tabs new https://example.com
browser-harness tabs switch <target-id>

# Navigation & inspection
browser-harness goto https://example.com
browser-harness page-info
browser-harness js "document.title"
browser-harness screenshot --out page.png --max-width 1280

# Real CDP input
browser-harness click --selector "button[type=submit]"
browser-harness type --selector "input[name=q]" --clear --enter "hello world"
browser-harness key Enter
browser-harness scroll --dy 600

# Raw CDP escape hatch (any CDP domain/method)
browser-harness cdp Network.enable
browser-harness cdp Page.reload '{"ignoreCache":true}'

# Ultrafast Jev agent loop (requires TYPESAFE_API_KEY; TEXT_MODEL_API_KEY for typing)
browser-harness jev --url https://www.google.com/travel/flights "Search flights from Zurich to London"
```

## MCP Server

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
