# Security Policy

## Reporting a Vulnerability

Please do **not** open a public GitHub issue for security vulnerabilities.

Report security issues directly to Stream's security team at **security@getstream.io** with steps to reproduce and any relevant details.

## Scope Notes

- Keep `STREAM_API_KEY` and `STREAM_API_SECRET` in local `.env` or `~/.stream-code/.env` files (never commit them; `.env` is ignored in `.gitignore`).
- File tools enforce workspace path and symlink containment (`workspace.go`).
- By default, file edits, shell commands, and write-enabled parallel subagents prompt for explicit approval (`manual` mode); pass `-sandbox` to run edits on an isolated temporary copy.
