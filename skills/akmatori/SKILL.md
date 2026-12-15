---
name: akmatori
description: >-
  Operate an Akmatori installation (self-hosted AIOps: alerts in, LLM agent investigations, approval-gated
  remediation) from the shell with the `akm` CLI instead of the web dashboard. Use it to read incidents,
  agent answers, timelines, alerts and proposals; to approve or reject proposals; and to create or change
  connectors, tools (SSH, Kubernetes, Zabbix, ...), alert sources, skills, runbooks, memories, cron jobs
  and LLM settings. JSON output by default, `--text` for humans.
---

# akm (Akmatori from the command line)

`akm` is a thin client over the Akmatori REST API (`/api/...`, spec at `akm openapi`). Every command prints
the API's JSON unchanged on stdout, so pipe into `jq` or parse it directly. `--text` renders lists as tables
and objects as `key: value` lines. Errors are one JSON object on stderr (`status`, `method`, `path`,
`error`) with exit code 2; usage mistakes exit 1.

## Connect once

```bash
akm login --url http://localhost:8080 --username admin --password-stdin   # reads the password from stdin
akm system status                                                          # worker connected?
```

The token lands in `~/.config/akm/config.json` (mode 600). Environment overrides: `AKM_URL`, `AKM_TOKEN`,
`AKM_USERNAME`, `AKM_PASSWORD`, `AKM_CONFIG`. When a call answers 401 and a username and password are
available, `akm` logs in again once and retries, so unattended scripts can rely on `AKM_PASSWORD`.

## Shape of every command

```
akm [--url U] [--token T] [--text] <resource> <verb> [id] [-q key=value ...] [--data JSON|@file|-]
akm api <METHOD> </api/path> [--data ...]     # any endpoint, also ones without a verb yet
akm help [resource]                            # verbs, methods and paths of a resource
```

`--data` takes inline JSON, `@file.json`, or `-` for stdin. `-q` adds query parameters and repeats.

## Read incidents and agent work

```bash
akm incidents list --text                                   # newest first; -q status=completed -q per_page=50
akm incidents list -q from=2026-12-01T00:00:00Z -q to=2026-12-14T00:00:00Z
akm incidents get <uuid>                                    # runs, response (newest answer), full_log, tokens
akm incidents response <uuid>                               # the agent's final answer only
akm incidents alerts <uuid>                                 # alert rows linked to the incident (fired_at ASC)
akm requests get <scope-uuid>                               # non-incident work: API tasks, Slack mentions, cron ticks
akm events list                                             # every inbound item with its class (alert/change/info/request)
akm events raw -q uuid=<event-uuid>                         # the raw webhook payload
```

An `incidents` row exists only for alerts. Request work (an API task, a cron tick) has runs and an event, no
incident; its scope uuid comes back from `akm incidents report`.

## Act on incidents and proposals

```bash
akm incidents report --data '{"task":"Check why app X returns 500 since 10:00; the error log is at ..."}'
akm incidents close <uuid> --data '{"reason":"fixed by hand"}'
akm incidents feedback <uuid> --data '{"feedback":"The real cause was a full disk, not a config change."}'
akm alerts resolve <alert-uuid>
akm proposals list -q status=pending --text                 # runbook_new/update, memory_*, cron_*, skill_prompt_update
akm proposals get <uuid>
akm proposals approve <uuid>                                # applies through the normal managers
akm proposals reject <uuid> --data '{"reason":"duplicate of runbook 12"}'
akm proposals say <uuid> --data '{"message":"Shorten the runbook to the three commands that mattered."}'
```

## Configure the install

```bash
akm connectors list --text; akm connectors get <uuid>       # one connector = one endpoint with one credential set
akm tool-types list | jq '.[] | {id, name}'                 # ssh=1 on a fresh install; the schema tells the settings keys
akm tools create --data @ssh.json                           # see the SSH example below
akm tools add-ssh-key <tool-id> --data '{"name":"ops","private_key":"-----BEGIN OPENSSH PRIVATE KEY-----\n...","is_default":true}'
akm alert-source-types list | jq '.[].name'                 # alertmanager, pagerduty, grafana, datadog, zabbix
akm alert-sources create --data '{"source_type_name":"alertmanager","name":"Uptime Kuma"}'   # answer carries webhook_secret
akm skills list --text; akm skills prompt <name>; akm skills set-prompt <name> --data @prompt.json
akm runbooks create --data '{"title":"Disk full on web hosts","content":"1. df -h ..."}'
akm memories list -q scope=global --text; akm memories create --data '{"scope":"global","type":"fact","name":"...","description":"...","body":"..."}'
akm cron-jobs create --data '{"name":"Nightly health","schedule":"0 6 * * *","prompt":"...","tools_enabled":true,"builtin_tools":["events","runbooks","memory"]}'
akm settings general; akm settings set-general --data '{"base_url":"https://akmatori.example.com","alert_monitor_window_minutes":120}'
akm settings llm --text
akm settings llm-create --data '{"provider":"openrouter","name":"Sonnet","api_key":"sk-or-...","model":"anthropic/claude-sonnet-5.5"}'
akm settings llm-activate <id>; akm settings llm-fallback <id>
akm settings codex-auth-start                               # prints user_code for the ChatGPT device sign-in
```

SSH tool example (`ssh.json`), read-only host with an operator command policy:

```json
{"tool_type_id": 1, "name": "Web hosts (read-only)", "logical_name": "web_ssh",
 "settings": {"ssh_hosts": [{"hostname": "web-1", "address": "10.0.0.5", "user": "deploy", "port": 22, "allow_write_commands": false}],
              "ssh_known_hosts_policy": "auto_add", "allow_adhoc_connections": false,
              "ssh_allowed_commands": "systemctl restart nginx\nphp artisan queue:restart",
              "ssh_denied_commands": "reboot\nshutdown\nrm"}}
```

Webhook URL for an alert source: `<base_url>/webhook/alert/<alert-source-uuid>`, secret in the header the
type expects (`X-Alertmanager-Secret` for the Alertmanager type).

## Rules for agents

- Read freely. Create and update are ordinary work. `delete`, `close`, `approve` and `reject` change state
  other people rely on: do them when the task says so, and name what you changed in your report.
- Never paste API keys, webhook secrets or private keys into reports or commits; `akm` prints them only
  where the API does (creation responses).
- Credentials go in once through `tools create` / `add-ssh-key` / `llm-create` and are stored encrypted by
  the install; `tools get` does not return them.
- When a verb is missing, use `akm api METHOD /api/path` and consider adding the verb to `cmd/akm/main.go`;
  an API change updates this skill and `docs/openapi.yaml` in the same PR.
- `akm openapi` is the install's own spec; a few routes (`/api/runbooks`, `/api/proposals`, `/api/events`,
  `/api/http-connectors`, incident sub-routes) are implemented but not yet documented there.
