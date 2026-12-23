# Stream Code (`stream-code-go`)

[![CI](https://github.com/GetStream/stream-code-go/actions/workflows/ci.yml/badge.svg)](https://github.com/GetStream/stream-code-go/actions/workflows/ci.yml)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Open-source multi-model Go terminal coding agent running on [Stream Agents](https://github.com/GetStream/Agents) (`github.com/GetStream/stream-agents-go`). One Go SDK for all models, no local backend to host.

![Stream Code demo](assets/demo.gif)

## Quick Start

Requires **Go 1.26+**. No local backend to run: this CLI connects directly to Stream's hosted production API, where one key routes Anthropic, OpenAI, Google, xAI, DeepSeek, Kimi, and Gemma models.

### 1. Clone the repo

```bash
git clone https://github.com/GetStream/stream-code-go && cd stream-code-go
```

### 2. Get API keys into `.env`

Use the Stream CLI to create a free hosted guest app ($1 Agents credit, no account required) and generate `.env`:

```bash
curl -fsSL https://getstream.io/cli.sh | bash   # install Stream CLI (open a new terminal if `getstream` is not found)
getstream init --guest                          # create a hosted Stream app (pick 3 to skip editor skills)
getstream env --target web                      # write STREAM_API_KEY and STREAM_API_SECRET into .env
```

*(Prefer the web dashboard? Sign up at [dashboard.getstream.io/signup](https://dashboard.getstream.io/signup/), run `cp .env.example .env`, and paste your `STREAM_API_KEY` and `STREAM_API_SECRET`. Run `getstream claim` anytime to keep a guest app.)*

### 3. Run Stream Code

Run on the bundled Go concurrency challenge in a safe temp sandbox:

```bash
go run . -demo
```

Or run directly in the current directory (or install once and run inside **any** project folder — default configs and skills are embedded in the binary):

```bash
go install .
cd /path/to/your/project
stream-code-go                                  # reads ./.env or ~/.stream-code/.env
```

*(Add `-sandbox` anytime to test edits on an isolated temp copy without touching your repo.)*

## Screenshots

| Workflow Modes (`/mode`, `Shift+Tab`) | Approval Preview (`/approval`) |
| --- | --- |
| ![Modes](assets/modes.jpg) | ![Approvals](assets/approval.jpg) |

| Parallel Subagents & Highlighted `/skills` + `@file` | Open Models & Live `/context` |
| --- | --- |
| ![Multitask](assets/multitask.jpg) | ![Context](assets/context.jpg) |

## Modes (`Shift+Tab` or `/mode`)

| Mode | Behavior |
| --- | --- |
| `Agent` *(default)* | Single-agent coding (`list_files`, `search_files`, `read_file`, `edit_file`, `write_file`, `run_command`, `run_go_test`) |
| `Ask` | Read-only codebase Q&A (`list_files`, `search_files`, `read_file` only) |
| `Plan` | Read-only exploration & step-by-step plan before edits |
| `Multitask` | Spawns parallel general-purpose (or custom) subagents across any routed models |

## Commands & Shortcuts

| Command / Key | What it does |
| --- | --- |
| `/model` | Hot-swap active model mid-session (`Opus 5.6`, `GPT-6.3 Astra`, `Gemini 4`, `Grok 4.7`, `DeepSeek V4.1`, `Kimi K3.1 Pro`, `Gemma 4 26B`) via `session.Update` |
| `/mode` · `Shift+Tab` | Switch mode (`Agent`, `Ask`, `Plan`, `Multitask`) |
| `/approval` | Toggle `manual` (`[y]` allow once · `[a]` auto-accept · `[n]` deny, with live diff/command preview) vs `auto-accept` |
| `/context` | Live context window bar, prompt token split, cost & router-verified models (`GET /v1/agents/sessions/{id}/tokens`) |
| `/skills` · `/agents` | List synced markdown skills and built-in/custom subagents |
| `/mcp` | List live built-in & custom MCP/OAuth connectors (`GET /v1/agents/connectors`) |
| `/diff` · `/test` | Colorized diff of workspace changes · live `go test -race -count=1 ./...` |
| `/clear` · `/theme` · `/help` | Start a fresh session · switch light/dark theme (`auto` by default) · keyboard shortcuts |
| `Tab` · `@file` | Inline ghost completion + Tab autocomplete for `/commands`, `/skills`, args & workspace `@files` |
| `PgUp/PgDn` · `Esc` | Scroll transcript · cancel active generation/subagents without exiting (`Ctrl+U` clears input) |

## Flags

| Flag | Default | What it does |
| --- | --- | --- |
| `-demo` | `false` | Run on `./challenge` in an isolated temp sandbox (protects `*_test.go`) |
| `-sandbox` | `false` | Copy `-dir` to an isolated temp directory before running |
| `-dir` | `.` | Target working directory |
| `-model` | `anthropic/claude-opus-5-6` | Starting LLM (swap anytime via `/model`) |
| `-mode` | `agent` | Starting mode: `agent`, `ask`, `plan`, or `multitask` |
| `-approval` | `manual` | Edit/command approval policy: `manual` or `auto` |
| `-theme` | `auto` | Color theme: `auto` (detects light/dark terminal), `dark`, or `light` |

## Codebase Layout

| File | Responsibility |
| --- | --- |
| `main.go` | CLI flags, `.env` loading, embedded default `agent/` configs & skills |
| `models.go` | Model & mode catalogs, UI events, custom subagent markdown loader |
| `orchestrator.go` | Stream Agents session lifecycle, `/model` hot-swap, `/context`, tool registry, parallel worker subagents |
| `workspace.go` | Symlink-safe path checks, search, surgical edits, diffs, bounded command execution |
| `proc_unix.go` | Process-group isolation so `Esc` and timeouts kill child process trees cleanly |
| `tui.go`, `tui_input.go`, `tui_view.go` | Bubble Tea state, line editor + Tab autocomplete, views & `/context` |
| `markdown.go`, `theme.go` | Terminal Markdown renderer and adaptive light/dark palette |
| `agent/` | Orchestrator & worker `agent.yaml`, instructions, and synced markdown skills |

## Build Your Own

Drop `*.md` skills into `agent/orchestrator/skills/` (or `.stream-code/skills/`), optional custom subagents into `agent/agents/` (or `.stream-code/agents/`), or bind MCP/HTTP connectors in `agent/orchestrator/agent.yaml`. See the [Stream Agents Go Quickstart](https://getstream.io/agents/docs/quickstart/?server=go-golang).

## License

MIT — see [LICENSE](LICENSE).
