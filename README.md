# Stream Code (`stream-code-go`)

Open-source multi-model Go terminal coding agent powered by [Stream Agents](https://github.com/GetStream/Agents) (`github.com/GetStream/stream-agents-go`) — zero vendor SDKs.

![Stream Code demo](assets/demo.gif)

## Quick Start

1. Get an API key & secret from [getstream.io](https://getstream.io/dashboard/) (one key routes every closed and open-weights provider).
2. Configure `.env` and run:

```bash
cp .env.example .env
# set STREAM_API_KEY and STREAM_API_SECRET in .env
go run .
```

Run on your own Go package (edits an isolated temp copy unless `-inplace` is set):

```bash
go run . -dir ./path/to/pkg -inplace
```

Against a local [Stream Agents](https://github.com/GetStream/Agents) router:

```bash
STREAM_ACCELERATION_URL=http://localhost:8080 STREAM_ACCELERATION_CUSTOMER_ID=acme go run .
```

## Screenshots

| Workflow Modes (`/mode`, `Shift+Tab`) | Edit Approvals (`/approval`) |
| --- | --- |
| ![Modes](assets/modes.jpg) | ![Approvals](assets/approval.jpg) |

| Parallel Subagents (`Multitask`) | Live Model Hot-Swap (`/model`) |
| --- | --- |
| ![Multitask](assets/multitask.jpg) | ![Models](assets/models.jpg) |

## Modes (`Shift+Tab` or `/mode`)

| Mode | Behavior |
| --- | --- |
| `Agent` *(default)* | Single-agent direct coding (`read`, `edit`, `go test -race`) |
| `Ask` | Read-only codebase Q&A |
| `Plan` | Read-only exploration & step-by-step plan |
| `Multitask` | Parallel cross-provider subagents (`Opus 5.6` coder + `GPT-6.3 Astra` reviewer + `Gemini 4 Neon` auditor) |

## Commands

| Command | What it does |
| --- | --- |
| `/model` | Hot-swap active model mid-session (`Opus 5.6`, `GPT-6.3 Astra`, `Gemini 4`, `Grok 4.7`, `DeepSeek V4.1`, `Kimi K3.1 Pro`, `Gemma 4 26B`) via `session.Update` |
| `/mode` | Switch mode (`Agent`, `Ask`, `Plan`, `Multitask`) |
| `/approval` | Toggle `manual` (`[y]` allow once · `[a]` auto-accept · `[n]` deny) vs `auto-accept` |
| `/skills` | List markdown skills synced from `agent/orchestrator/skills/` via `agent.Sync()` |
| `/mcp` | List live built-in & custom MCP/OAuth connectors (`GET /v1/agents/connectors`) |
| `/diff` | Colorized diff of workspace changes |
| `/test` | Run `go test -race -count=1 ./...` live |

## Customize

Drop `*.md` skills into `agent/orchestrator/skills/` or bind MCP/HTTP connectors in `agent/orchestrator/agent.yaml` to turn this CLI into your own branded coding or domain agent.
