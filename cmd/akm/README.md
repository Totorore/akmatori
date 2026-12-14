# akm: Akmatori from the command line

`akm` is a dependency-free Go client for the Akmatori REST API, written for operators who live in a
terminal and for AI agents that run an installation without the dashboard. Every command prints the API's
JSON response; `--text` renders tables and key/value lines for people.

```bash
make build-akm                       # or: go build ./cmd/akm
./akm login --url http://localhost:8080 --username admin --password-stdin
./akm incidents list --text
./akm incidents response <uuid>
./akm proposals approve <uuid>
./akm tools create --data @ssh.json
./akm api GET /api/system/status     # any endpoint
./akm help settings                  # verbs of one resource
```

## Conventions

- Output is the API's JSON, pretty-printed, on stdout. `--text` renders lists as a table of the common
  columns and objects as `key: value` lines, long fields last. `--raw` prints the body as received.
- Errors are one JSON object on stderr (`status`, `method`, `path`, `error`) with exit code 2. Usage
  errors exit 1.
- Positional arguments fill the path placeholders in order (`akm connectors detach <uuid> <kind> <id>`).
- `-q key=value` adds query parameters; `--data` takes inline JSON, `@file` or `-` (stdin) and is validated
  as JSON before the request is sent.
- Configuration: `~/.config/akm/config.json` (`url`, `token`, `username`; mode 600), overridden by
  `AKM_URL`, `AKM_TOKEN`, `AKM_USERNAME`, `AKM_PASSWORD`, `AKM_CONFIG`, overridden by `--url`/`--token`.
  A 401 triggers one re-login when a username and password are known.

## Resources

`akm help` lists them; `akm help <resource>` lists the verbs with method and path. The table in
`main.go` (`resources`) is the single source of truth, so adding an endpoint is one line.

| Resource | Verbs |
|---|---|
| incidents | list, get, response, alerts, close, feedback, extract-memory, extract-memory-backfill, sweep-stale, report |
| requests | get, response |
| events | list, raw |
| alerts | resolve, move, unlink |
| proposals | list, count, get, approve, reject, chat, say |
| connectors | list, catalog, lookup, get, rename, delete, attach, detach |
| tools | list, get, create, update, delete, ssh-keys, add-ssh-key |
| tool-types, alert-source-types | list |
| http-connectors, alert-sources, runbooks, channels | list, get, create, update, delete |
| skills | list, get, create, update, delete, prompt, set-prompt, sync |
| memories | list, get, create, update, delete, scopes, export, from-text |
| cron-jobs | list, get, create, update, delete, run |
| integrations | list, get, create, update, delete, test |
| mcp-servers | list, get, create, update, delete, status, test, test-stored, oauth-start, oauth-disconnect |
| context | list, get, delete, download, validate |
| formatting-rules | list, create, update, delete, reorder |
| settings | general, set-general, llm, llm-create, llm-update, llm-delete, llm-activate, llm-fallback, llm-clear-fallback, codex-auth, codex-auth-start, codex-auth-cancel, codex-auth-disconnect, proxy, set-proxy, retention, set-retention, formatting, set-formatting |
| system | status, health |

`akm openapi` prints the install's OpenAPI document; `akm api METHOD PATH` reaches anything the table
does not name yet.

## Agent skill

`cmd/akm/skill/SKILL.md` is an [Agent Skills](https://github.com/agentskills/agentskills) document for
Claude Code, Codex and similar agents: symlink the `skill` directory as `akm` into the agent's skills
folder (for example `~/.claude/skills/akm`).
