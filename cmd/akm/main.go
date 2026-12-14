// Command akm is a command-line client for the Akmatori API, written for
// operators and for AI agents that run an Akmatori installation without the
// web dashboard.
//
// Every command prints the API's JSON response unchanged on stdout. With --text
// the result is rendered as a table (lists) or key/value lines (objects) for a
// human reader. Errors go to stderr as one JSON object and exit with status 2.
//
//	akm login --url http://localhost:8080 --username admin --password-stdin
//	akm incidents list -q status=completed --text
//	akm incidents get <uuid>
//	akm proposals approve <uuid>
//	akm tools create --data @ssh-tool.json
//	akm api GET /api/system/status
//
// Configuration: ~/.config/akm/config.json (url, token, username), overridden by
// AKM_URL, AKM_TOKEN, AKM_USERNAME and AKM_PASSWORD, overridden by flags. When a
// request answers 401 and a username and password are known, akm logs in again
// once and retries.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const version = "0.1.0"

// action is one API operation reachable as "akm <resource> <verb>".
type action struct {
	Verb   string
	Method string
	Path   string // {id}, {a}, {b} are filled from the positional arguments
	Body   bool   // accepts --data
	Help   string
}

type resource struct {
	Name    string
	Help    string
	Actions []action
}

// crud returns the five standard operations for a collection endpoint.
func crud(base string, idName string) []action {
	id := "{id}"
	return []action{
		{"list", "GET", base, false, "list all"},
		{"get", "GET", base + "/" + id, false, "show one by " + idName},
		{"create", "POST", base, true, "create (--data JSON)"},
		{"update", "PUT", base + "/" + id, true, "update by " + idName + " (--data JSON)"},
		{"delete", "DELETE", base + "/" + id, false, "delete by " + idName},
	}
}

var resources = []resource{
	{"incidents", "production problems opened by alerts", []action{
		{"list", "GET", "/api/incidents", false, "list (-q status=..., -q from=..., -q to=..., -q page=N, -q per_page=N)"},
		{"get", "GET", "/api/incidents/{id}", false, "full incident: runs, response, full_log"},
		{"response", "GET", "/api/incidents/{id}/response", false, "the newest agent answer only"},
		{"alerts", "GET", "/api/incidents/{id}/alerts", false, "alerts linked to the incident"},
		{"close", "POST", "/api/incidents/{id}/close", true, "close manually"},
		{"feedback", "POST", "/api/incidents/{id}/feedback", true, "operator feedback: --data '{\"feedback\":\"...\"}'"},
		{"extract-memory", "POST", "/api/incidents/{id}/extract-memory", false, "run the post-incident memory pass"},
		{"extract-memory-backfill", "POST", "/api/incidents/extract-memory-backfill", true, "memory pass for older incidents"},
		{"sweep-stale", "POST", "/api/incidents/sweep-stale", false, "close stale incidents (-q dry_run=true to preview)"},
		{"report", "POST", "/api/incidents", true, "report an alert or ask for request work: --data '{\"task\":\"...\"}'"},
	}},
	{"requests", "non-incident agent work (API tasks, Slack mentions, cron ticks)", []action{
		{"get", "GET", "/api/requests/{id}", false, "request work by scope uuid"},
		{"response", "GET", "/api/requests/{id}/response", false, "the newest answer only"},
	}},
	{"events", "every inbound item, classified alert/change/info/request", []action{
		{"list", "GET", "/api/events", false, "list events"},
		{"raw", "GET", "/api/events/raw", false, "raw payload of one event (-q uuid=...)"},
	}},
	{"alerts", "alert rows attached to incidents", []action{
		{"resolve", "POST", "/api/alerts/{id}/resolve", false, "mark an alert resolved"},
		{"move", "POST", "/api/alerts/{id}/move", true, "move to another incident: --data '{\"incident_uuid\":\"...\"}'"},
		{"unlink", "POST", "/api/alerts/{id}/unlink", false, "detach into its own incident"},
	}},
	{"proposals", "self-improvement proposals (runbooks, memories, cron jobs, skill prompts)", []action{
		{"list", "GET", "/api/proposals", false, "list (-q status=pending, -q kind=runbook_new)"},
		{"count", "GET", "/api/proposals/count", false, "pending count"},
		{"get", "GET", "/api/proposals/{id}", false, "one proposal"},
		{"approve", "POST", "/api/proposals/{id}/approve", false, "approve and apply"},
		{"reject", "POST", "/api/proposals/{id}/reject", true, "reject (--data '{\"reason\":\"...\"}' optional)"},
		{"chat", "GET", "/api/proposals/{id}/chat", false, "refinement chat transcript"},
		{"say", "POST", "/api/proposals/{id}/chat", true, "send a chat turn: --data '{\"message\":\"...\"}'"},
	}},
	{"connectors", "everything the agent connects to; parts are tools, alert sources, channels, MCP servers", []action{
		{"list", "GET", "/api/connectors", false, "list connectors"},
		{"catalog", "GET", "/api/connectors/catalog", false, "catalog of connector kinds"},
		{"lookup", "GET", "/api/connectors/lookup", false, "find the connector of a part (-q kind=tool -q id=4)"},
		{"get", "GET", "/api/connectors/{id}", false, "one connector with its parts"},
		{"rename", "PUT", "/api/connectors/{id}", true, "rename: --data '{\"name\":\"...\"}'"},
		{"delete", "DELETE", "/api/connectors/{id}", false, "delete the connector and its parts"},
		{"attach", "POST", "/api/connectors/{id}/parts", true, "attach a part: --data '{\"kind\":\"tool\",\"id\":4}'"},
		{"detach", "DELETE", "/api/connectors/{id}/parts/{a}/{b}", false, "detach: akm connectors detach <uuid> <kind> <part-id>"},
	}},
	{"tools", "connector tool instances (SSH, Zabbix, Kubernetes, ...)", append(crud("/api/tools", "id"), []action{
		{"ssh-keys", "GET", "/api/tools/{id}/ssh-keys", false, "SSH keys of an SSH tool"},
		{"add-ssh-key", "POST", "/api/tools/{id}/ssh-keys", true, "--data '{\"name\":\"...\",\"private_key\":\"...\",\"is_default\":true}'"},
	}...)},
	{"tool-types", "available tool types and their settings schemas", []action{
		{"list", "GET", "/api/tool-types", false, "list tool types (id, name, schema)"},
	}},
	{"http-connectors", "custom HTTP API connectors", crud("/api/http-connectors", "id")},
	{"alert-sources", "inbound webhook alert sources", crud("/api/alert-sources", "uuid")},
	{"alert-source-types", "supported alert source types", []action{
		{"list", "GET", "/api/alert-source-types", false, "list types and default field mappings"},
	}},
	{"skills", "agent skills (Agent Skills format)", append(crud("/api/skills", "name"), []action{
		{"prompt", "GET", "/api/skills/{id}/prompt", false, "the SKILL.md body"},
		{"set-prompt", "PUT", "/api/skills/{id}/prompt", true, "--data '{\"prompt\":\"...\"}'"},
		{"sync", "POST", "/api/skills/sync", false, "re-read skills from disk"},
	}...)},
	{"runbooks", "operator runbooks the agent searches", crud("/api/runbooks", "id")},
	{"memories", "cross-incident memory", append(crud("/api/memories", "id"), []action{
		{"scopes", "GET", "/api/memories/scopes", false, "memory scopes"},
		{"export", "GET", "/api/memories/export", false, "export all memories"},
		{"from-text", "POST", "/api/memories/from-text", true, "draft a memory from operator text: --data '{\"text\":\"...\"}'"},
	}...)},
	{"cron-jobs", "scheduled agent runs", append(crud("/api/cron-jobs", "uuid"), []action{
		{"run", "POST", "/api/cron-jobs/{id}/run", false, "run now"},
	}...)},
	{"channels", "message destinations of messaging connectors", crud("/api/channels", "uuid")},
	{"integrations", "messaging integrations (Slack, Telegram, Discord, Zulip)", append(crud("/api/integrations", "uuid"), []action{
		{"test", "POST", "/api/integrations/{id}/test", false, "test the integration"},
	}...)},
	{"mcp-servers", "remote MCP servers", append(crud("/api/mcp-servers", "id"), []action{
		{"status", "GET", "/api/mcp-servers/status", false, "connection status of all servers"},
		{"test", "POST", "/api/mcp-servers/test", true, "test a configuration before saving (--data JSON)"},
		{"test-stored", "POST", "/api/mcp-servers/{id}/test", false, "test a stored server"},
		{"oauth-start", "POST", "/api/mcp-servers/{id}/oauth/start", false, "start the OAuth sign-in"},
		{"oauth-disconnect", "POST", "/api/mcp-servers/{id}/oauth/disconnect", false, "drop the OAuth grant"},
	}...)},
	{"context", "uploaded reference documents", []action{
		{"list", "GET", "/api/context", false, "list context files"},
		{"get", "GET", "/api/context/{id}", false, "one context file"},
		{"delete", "DELETE", "/api/context/{id}", false, "delete a context file"},
		{"download", "GET", "/api/context/{id}/download", false, "download the file content"},
		{"validate", "POST", "/api/context/validate", true, "validate references"},
	}},
	{"formatting-rules", "output formatting rules", []action{
		{"list", "GET", "/api/formatting-rules", false, "list rules"},
		{"create", "POST", "/api/formatting-rules", true, "create a rule"},
		{"update", "PUT", "/api/formatting-rules/{id}", true, "update a rule"},
		{"delete", "DELETE", "/api/formatting-rules/{id}", false, "delete a rule"},
		{"reorder", "PUT", "/api/formatting-rules/reorder", true, "reorder rules"},
	}},
	{"settings", "general, LLM, proxy, retention and formatting settings", []action{
		{"general", "GET", "/api/settings/general", false, "general settings (base_url, correlation, monitor window, ...)"},
		{"set-general", "PUT", "/api/settings/general", true, "update general settings (--data JSON)"},
		{"llm", "GET", "/api/settings/llm", false, "LLM configurations, active_id and fallback_id"},
		{"llm-create", "POST", "/api/settings/llm", true, "--data '{\"provider\":\"openrouter\",\"name\":\"...\",\"api_key\":\"...\",\"model\":\"...\"}'"},
		{"llm-update", "PUT", "/api/settings/llm/{id}", true, "update one configuration"},
		{"llm-delete", "DELETE", "/api/settings/llm/{id}", false, "delete one configuration"},
		{"llm-activate", "PUT", "/api/settings/llm/{id}/activate", false, "make a configuration the active one"},
		{"llm-fallback", "PUT", "/api/settings/llm/{id}/fallback", false, "make a configuration the fallback"},
		{"llm-clear-fallback", "DELETE", "/api/settings/llm/{id}/fallback", false, "remove the fallback"},
		{"codex-auth", "GET", "/api/settings/llm/codex-auth", false, "ChatGPT device sign-in status"},
		{"codex-auth-start", "POST", "/api/settings/llm/codex-auth", false, "start the device sign-in (prints user_code)"},
		{"codex-auth-cancel", "PATCH", "/api/settings/llm/codex-auth", false, "cancel a pending sign-in"},
		{"codex-auth-disconnect", "DELETE", "/api/settings/llm/codex-auth", false, "disconnect the ChatGPT account"},
		{"proxy", "GET", "/api/settings/proxy", false, "proxy settings"},
		{"set-proxy", "PUT", "/api/settings/proxy", true, "update proxy settings"},
		{"retention", "GET", "/api/settings/retention", false, "retention settings"},
		{"set-retention", "PUT", "/api/settings/retention", true, "update retention settings"},
		{"formatting", "GET", "/api/settings/formatting", false, "formatting settings"},
		{"set-formatting", "PUT", "/api/settings/formatting", true, "update formatting settings"},
	}},
	{"system", "install health", []action{
		{"status", "GET", "/api/system/status", false, "worker connection status"},
		{"health", "GET", "/health", false, "liveness"},
	}},
}

type config struct {
	URL      string `json:"url"`
	Token    string `json:"token"`
	Username string `json:"username,omitempty"`
}

func configPath() string {
	if p := os.Getenv("AKM_CONFIG"); p != "" {
		return p
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "akm", "config.json")
}

func loadConfig() config {
	var c config
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if v := os.Getenv("AKM_URL"); v != "" {
		c.URL = v
	}
	if v := os.Getenv("AKM_TOKEN"); v != "" {
		c.Token = v
	}
	if v := os.Getenv("AKM_USERNAME"); v != "" {
		c.Username = v
	}
	return c
}

func saveConfig(c config) error {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

// options are the global flags, parsed from anywhere on the command line.
type options struct {
	url, token, data string
	text, raw        bool
	query            []string
	username         string
	password         string
	passwordStdin    bool
	timeout          time.Duration
}

func parseArgs(argv []string) (options, []string, error) {
	o := options{timeout: 60 * time.Second}
	var rest []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		next := func() (string, error) {
			if i+1 >= len(argv) {
				return "", fmt.Errorf("flag %s needs a value", a)
			}
			i++
			return argv[i], nil
		}
		var err error
		switch {
		case a == "--text", a == "-t":
			o.text = true
		case a == "--raw":
			o.raw = true
		case a == "--password-stdin":
			o.passwordStdin = true
		case a == "--url":
			o.url, err = next()
		case a == "--token":
			o.token, err = next()
		case a == "--data", a == "-d":
			o.data, err = next()
		case a == "-q", a == "--query":
			var v string
			v, err = next()
			o.query = append(o.query, v)
		case a == "--username", a == "-u":
			o.username, err = next()
		case a == "--password":
			o.password, err = next()
		case a == "--timeout":
			var v string
			if v, err = next(); err == nil {
				o.timeout, err = time.ParseDuration(v)
			}
		case strings.HasPrefix(a, "--url="):
			o.url = strings.TrimPrefix(a, "--url=")
		case strings.HasPrefix(a, "--data="):
			o.data = strings.TrimPrefix(a, "--data=")
		case strings.HasPrefix(a, "-q="), strings.HasPrefix(a, "--query="):
			o.query = append(o.query, a[strings.Index(a, "=")+1:])
		case strings.HasPrefix(a, "-") && a != "-":
			return o, nil, fmt.Errorf("unknown flag %s", a)
		default:
			rest = append(rest, a)
		}
		if err != nil {
			return o, nil, err
		}
	}
	return o, rest, nil
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "akm %s: Akmatori from the command line, for operators and agents.\n\n", version)
	fmt.Fprintln(w, "usage: akm [flags] <resource> <verb> [id] [extra ids]")
	fmt.Fprintln(w, "       akm login [--url URL] [--username U] [--password P | --password-stdin]")
	fmt.Fprintln(w, "       akm api <METHOD> <path> [--data JSON]    any endpoint, e.g. akm api GET /api/system/status")
	fmt.Fprintln(w, "       akm openapi                             the install's OpenAPI spec (YAML)")
	fmt.Fprintln(w, "       akm help [resource]                     verbs of one resource")
	fmt.Fprintln(w, "\nflags: --url URL  --token T  --text|-t  --raw  -q key=value (repeatable)  --data|-d JSON|@file|-  --timeout 60s")
	fmt.Fprintln(w, "env:   AKM_URL AKM_TOKEN AKM_USERNAME AKM_PASSWORD AKM_CONFIG (default ~/.config/akm/config.json)")
	fmt.Fprintln(w, "\nresources:")
	for _, r := range resources {
		fmt.Fprintf(w, "  %-20s %s\n", r.Name, r.Help)
	}
	fmt.Fprintln(w, "\nOutput is the API's JSON. --text renders lists as tables and objects as key: value lines.")
	fmt.Fprintln(w, "Errors: one JSON object on stderr, exit 2. Usage errors exit 1.")
}

func resourceHelp(w io.Writer, r resource) {
	fmt.Fprintf(w, "akm %s: %s\n\n", r.Name, r.Help)
	for _, a := range r.Actions {
		fmt.Fprintf(w, "  %-24s %-6s %-45s %s\n", a.Verb, a.Method, a.Path, a.Help)
	}
}

func findResource(name string) (resource, bool) {
	for _, r := range resources {
		if r.Name == name {
			return r, true
		}
	}
	return resource{}, false
}

func findAction(r resource, verb string) (action, bool) {
	for _, a := range r.Actions {
		if a.Verb == verb {
			return a, true
		}
	}
	return action{}, false
}

// fillPath substitutes {id}, {a} and {b} from the positional arguments.
func fillPath(path string, args []string) (string, error) {
	for _, ph := range []string{"{id}", "{a}", "{b}"} {
		if !strings.Contains(path, ph) {
			continue
		}
		if len(args) == 0 {
			return "", fmt.Errorf("missing argument for %s in %s", ph, path)
		}
		path = strings.Replace(path, ph, url.PathEscape(args[0]), 1)
		args = args[1:]
	}
	if len(args) > 0 {
		return "", fmt.Errorf("unexpected extra argument %q", args[0])
	}
	return path, nil
}

func readData(data string) ([]byte, error) {
	switch {
	case data == "":
		return nil, nil
	case data == "-":
		return io.ReadAll(os.Stdin)
	case strings.HasPrefix(data, "@"):
		return os.ReadFile(data[1:])
	default:
		return []byte(data), nil
	}
}

type client struct {
	cfg  config
	opts options
	http *http.Client
}

type apiError struct {
	Status int
	Body   []byte
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d", e.Status) }

func (c *client) do(method, path string, body []byte) ([]byte, string, error) {
	if c.cfg.URL == "" {
		return nil, "", errors.New("no Akmatori URL: run `akm login --url http://host:8080 ...` or set AKM_URL")
	}
	u := strings.TrimRight(c.cfg.URL, "/") + path
	if len(c.opts.query) > 0 {
		q := url.Values{}
		for _, kv := range c.opts.query {
			k, v, _ := strings.Cut(kv, "=")
			q.Add(k, v)
		}
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + q.Encode()
	}
	send := func(token string) (*http.Response, error) {
		req, err := http.NewRequest(method, u, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("User-Agent", "akm/"+version)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return c.http.Do(req)
	}
	resp, err := send(c.cfg.Token)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.canLogin() {
		resp.Body.Close()
		if err := c.login(); err != nil {
			return nil, "", err
		}
		if resp, err = send(c.cfg.Token); err != nil {
			return nil, "", err
		}
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return out, resp.Header.Get("Content-Type"), &apiError{Status: resp.StatusCode, Body: out}
	}
	return out, resp.Header.Get("Content-Type"), nil
}

func (c *client) canLogin() bool {
	return c.password() != "" && c.cfg.Username != ""
}

func (c *client) password() string {
	if c.opts.password != "" {
		return c.opts.password
	}
	return os.Getenv("AKM_PASSWORD")
}

// login exchanges username and password for a JWT and stores it in the config file.
func (c *client) login() error {
	body, _ := json.Marshal(map[string]string{"username": c.cfg.Username, "password": c.password()})
	saveQuery := c.opts.query
	c.opts.query = nil
	token := c.cfg.Token
	c.cfg.Token = ""
	out, _, err := c.do("POST", "/auth/login", body)
	c.opts.query = saveQuery
	if err != nil {
		c.cfg.Token = token
		return fmt.Errorf("login failed: %w", err)
	}
	var r struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(out, &r); err != nil || r.Token == "" {
		return errors.New("login failed: no token in the response")
	}
	c.cfg.Token = r.Token
	if c.opts.token == "" && os.Getenv("AKM_TOKEN") == "" {
		if err := saveConfig(c.cfg); err != nil {
			fmt.Fprintf(os.Stderr, `{"warning":"token not saved: %s"}`+"\n", err)
		}
	}
	return nil
}

// ---- output -------------------------------------------------------------

func printJSON(b []byte) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		os.Stdout.Write(b)
		if len(b) > 0 && b[len(b)-1] != '\n' {
			fmt.Println()
		}
		return
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

var preferredColumns = []string{"id", "uuid", "name", "title", "status", "kind", "verb", "class", "provider", "model", "type", "scope", "source_type", "severity", "source_kind", "enabled", "active", "schedule", "started_at", "created_at", "updated_at"}

func printText(b []byte) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		os.Stdout.Write(b)
		return
	}
	// unwrap {"data":[...],"pagination":{...}} and similar envelopes
	if m, ok := v.(map[string]any); ok {
		for _, k := range []string{"data", "items", "incidents", "events", "proposals", "configs"} {
			if list, ok := m[k].([]any); ok && len(m) <= 3 {
				printTable(list)
				if p, ok := m["pagination"].(map[string]any); ok {
					fmt.Printf("\npage %v of %v, %v total\n", p["page"], p["total_pages"], p["total"])
				}
				return
			}
		}
		printObject(m)
		return
	}
	if list, ok := v.([]any); ok {
		printTable(list)
		return
	}
	fmt.Println(stringify(v))
}

func stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%g", t)
	case bool:
		if t {
			return "yes"
		}
		return "no"
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func printTable(list []any) {
	if len(list) == 0 {
		fmt.Println("(empty)")
		return
	}
	first, ok := list[0].(map[string]any)
	if !ok {
		for _, it := range list {
			fmt.Println(stringify(it))
		}
		return
	}
	var cols []string
	for _, k := range preferredColumns {
		if _, ok := first[k]; ok {
			cols = append(cols, k)
		}
		if len(cols) == 7 {
			break
		}
	}
	if len(cols) == 0 {
		for k := range first {
			cols = append(cols, k)
		}
		sort.Strings(cols)
		if len(cols) > 7 {
			cols = cols[:7]
		}
	}
	rows := make([][]string, 0, len(list))
	widths := make([]int, len(cols))
	for i, c := range cols {
		widths[i] = len(c)
	}
	for _, it := range list {
		m, _ := it.(map[string]any)
		row := make([]string, len(cols))
		for i, c := range cols {
			row[i] = truncate(stringify(m[c]), 48)
			if len(row[i]) > widths[i] {
				widths[i] = len(row[i])
			}
		}
		rows = append(rows, row)
	}
	line := func(cells []string) {
		for i, c := range cells {
			if i == len(cells)-1 {
				fmt.Print(c)
			} else {
				fmt.Printf("%-*s  ", widths[i], c)
			}
		}
		fmt.Println()
	}
	line(cols)
	for _, r := range rows {
		line(r)
	}
	fmt.Printf("\n%d rows\n", len(rows))
}

func printObject(m map[string]any) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var long []string
	for _, k := range keys {
		s := stringify(m[k])
		if strings.Contains(s, "\n") || len(s) > 120 {
			long = append(long, k)
			continue
		}
		fmt.Printf("%s: %s\n", k, s)
	}
	for _, k := range long {
		fmt.Printf("\n--- %s ---\n%s\n", k, stringify(m[k]))
	}
}

// ---- main ---------------------------------------------------------------

func fail(code int, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	b, _ := json.Marshal(map[string]any{"error": msg})
	fmt.Fprintln(os.Stderr, string(b))
	os.Exit(code)
}

func main() {
	opts, args, err := parseArgs(os.Args[1:])
	if err != nil {
		fail(1, "%s", err)
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		if len(args) > 1 {
			if r, ok := findResource(args[1]); ok {
				resourceHelp(os.Stdout, r)
				return
			}
			fail(1, "unknown resource %q", args[1])
		}
		usage(os.Stdout)
		return
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Println("akm " + version)
		return
	}

	cfg := loadConfig()
	if opts.url != "" {
		cfg.URL = opts.url
	}
	if opts.token != "" {
		cfg.Token = opts.token
	}
	if opts.username != "" {
		cfg.Username = opts.username
	}
	c := &client{cfg: cfg, opts: opts, http: &http.Client{Timeout: opts.timeout}}

	var method, path string
	var body []byte
	switch args[0] {
	case "login":
		if c.cfg.Username == "" {
			c.cfg.Username = "admin"
		}
		if opts.passwordStdin {
			b, _ := io.ReadAll(os.Stdin)
			c.opts.password = strings.TrimRight(string(b), "\r\n")
		}
		if c.password() == "" {
			fail(1, "login needs --password, --password-stdin or AKM_PASSWORD")
		}
		if err := c.login(); err != nil {
			fail(2, "%s", err)
		}
		out, _ := json.Marshal(map[string]any{"url": c.cfg.URL, "username": c.cfg.Username, "config": configPath(), "logged_in": true})
		fmt.Println(string(out))
		return
	case "api":
		if len(args) < 3 {
			fail(1, "usage: akm api <METHOD> <path> [--data JSON]")
		}
		method, path = strings.ToUpper(args[1]), args[2]
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
	case "openapi":
		method, path = "GET", "/api/openapi.yaml"
		opts.raw = true
	default:
		r, ok := findResource(args[0])
		if !ok {
			fail(1, "unknown resource %q (akm help lists them)", args[0])
		}
		if len(args) < 2 {
			resourceHelp(os.Stderr, r)
			os.Exit(1)
		}
		a, ok := findAction(r, args[1])
		if !ok {
			resourceHelp(os.Stderr, r)
			fail(1, "unknown verb %q for %s", args[1], r.Name)
		}
		method = a.Method
		if path, err = fillPath(a.Path, args[2:]); err != nil {
			fail(1, "%s", err)
		}
		if opts.data != "" && !a.Body {
			fail(1, "%s %s takes no --data", r.Name, a.Verb)
		}
	}
	if body, err = readData(opts.data); err != nil {
		fail(1, "cannot read --data: %s", err)
	}
	if body != nil && !json.Valid(body) {
		fail(1, "--data is not valid JSON")
	}

	out, ctype, err := c.do(method, path, body)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			var parsed any
			if json.Unmarshal(ae.Body, &parsed) != nil {
				parsed = strings.TrimSpace(string(ae.Body))
			}
			b, _ := json.Marshal(map[string]any{"status": ae.Status, "method": method, "path": path, "error": parsed})
			fmt.Fprintln(os.Stderr, string(b))
			os.Exit(2)
		}
		fail(2, "%s", err)
	}
	if len(out) == 0 {
		fmt.Printf(`{"status":"ok","method":%q,"path":%q}`+"\n", method, path)
		return
	}
	switch {
	case opts.raw || !strings.Contains(ctype, "json") && !json.Valid(out):
		os.Stdout.Write(out)
		if out[len(out)-1] != '\n' {
			fmt.Println()
		}
	case opts.text:
		printText(out)
	default:
		printJSON(out)
	}
}
