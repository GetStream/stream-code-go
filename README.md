# Stream Code (`stream-code-go`)

Open-source multi-model Go terminal coding agent running on [Stream Agents](https://github.com/GetStream/Agents) (`github.com/GetStream/stream-agents-go`). Zero vendor SDKs, no local backend to host.

![Stream Code demo](assets/demo.gif)

## Quick Start

Requires **Go 1.25+**. No local backend to run: this CLI connects directly to Stream's hosted production API, where one key routes Anthropic, OpenAI, Google, xAI, DeepSeek, Kimi, and Gemma models.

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

### 3. Start Stream Code

```bash
go run .
```

This opens the TUI on `./challenge` (a small Go package with concurrency bugs to try it out). To run on your own Go package instead:

```bash
go run . -dir ./path/to/pkg -inplace
```

## Screenshots

| Workflow Modes (`/mode`, `Shift+Tab`) | Edit Approvals (`/approval`) |
| --- | --- |
| ![Modes](assets/modes.jpg) | ![Approvals](assets/approval.jpg) |

| Parallel Subagents (`Multitask`) | Live Context & Open Models (`/context`) |
| --- | --- |
| ![Multitask](assets/multitask.jpg) | ![Context](assets/context.jpg) |

## Modes (`Shift+Tab` or `/mode`)

| Mode | Behavior |
| --- | --- |
| `Agent` *(default)* | Single-agent direct coding (`read`, `edit`, `go test -race`) |
| `Ask` | Read-only codebase Q&A |
| `Plan` | Read-only exploration & step-by-step plan |
| `Multitask` | Decomposes tasks dynamically across parallel general-purpose (or custom) subagents on any routed model |

## Commands

| Command | What it does |
| --- | --- |
| `/model` | Hot-swap active model mid-session (`Opus 5.6`, `GPT-6.3 Astra`, `Gemini 4`, `Grok 4.7`, `DeepSeek V4.1`, `Kimi K3.1 Pro`, `Gemma 4 26B`) via `session.Update` |
| `/mode` | Switch mode (`Agent`, `Ask`, `Plan`, `Multitask`) |
| `/approval` | Toggle `manual` (`[y]` allow once · `[a]` auto-accept · `[n]` deny) vs `auto-accept` |
| `/context` | Inspect live context window, prompt token split, cost & models verified by the router (`GET /v1/agents/sessions/{id}/tokens`) |
| `/skills` | List markdown skills synced from `agent/orchestrator/skills/` via `agent.Sync()` |
| `/mcp` | List live built-in & custom MCP/OAuth connectors (`GET /v1/agents/connectors`) |
| `/diff` | Colorized diff of workspace changes |
| `/test` | Run `go test -race -count=1 ./...` live |

## Build Your Own

Drop `*.md` skills into `agent/orchestrator/skills/`, optional custom subagents into `agent/agents/` (a general-purpose worker is built in), or bind MCP/HTTP connectors in `agent/orchestrator/agent.yaml`. See the [Stream Agents Go Quickstart](https://getstream.io/agents/docs/quickstart/?server=go-golang).
