package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseArgsSeparatesFlagsFromPositionals(t *testing.T) {
	opts, rest, err := parseArgs([]string{"incidents", "--text", "list", "-q", "status=completed", "-q=per_page=5", "--data", `{"a":1}`})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.text || opts.data != `{"a":1}` {
		t.Fatalf("flags not parsed: %+v", opts)
	}
	if len(opts.query) != 2 || opts.query[1] != "per_page=5" {
		t.Fatalf("query = %v", opts.query)
	}
	if strings.Join(rest, " ") != "incidents list" {
		t.Fatalf("rest = %v", rest)
	}
	if _, _, err := parseArgs([]string{"--bogus"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
	if _, _, err := parseArgs([]string{"--url"}); err == nil {
		t.Fatal("flag without value accepted")
	}
}

func TestFillPath(t *testing.T) {
	p, err := fillPath("/api/connectors/{id}/parts/{a}/{b}", []string{"u-1", "tool", "4"})
	if err != nil || p != "/api/connectors/u-1/parts/tool/4" {
		t.Fatalf("got %q, %v", p, err)
	}
	if _, err := fillPath("/api/tools/{id}", nil); err == nil {
		t.Fatal("missing id accepted")
	}
	if _, err := fillPath("/api/tools", []string{"extra"}); err == nil {
		t.Fatal("extra argument accepted")
	}
	p, _ = fillPath("/api/skills/{id}", []string{"a b/c"})
	if p != "/api/skills/a%20b%2Fc" {
		t.Fatalf("path not escaped: %q", p)
	}
}

func TestResourceTableIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range resources {
		if seen[r.Name] {
			t.Fatalf("duplicate resource %s", r.Name)
		}
		seen[r.Name] = true
		verbs := map[string]bool{}
		for _, a := range r.Actions {
			if verbs[a.Verb] {
				t.Fatalf("%s: duplicate verb %s", r.Name, a.Verb)
			}
			verbs[a.Verb] = true
			if !strings.HasPrefix(a.Path, "/") {
				t.Fatalf("%s %s: path %q is not absolute", r.Name, a.Verb, a.Path)
			}
			switch a.Method {
			case "GET", "POST", "PUT", "PATCH", "DELETE":
			default:
				t.Fatalf("%s %s: method %q", r.Name, a.Verb, a.Method)
			}
			if a.Method == "GET" && a.Body {
				t.Fatalf("%s %s: GET with a body", r.Name, a.Verb)
			}
		}
	}
}

func TestClientReloginOn401(t *testing.T) {
	var logins, calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login":
			logins++
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["username"] != "admin" || body["password"] != "pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "fresh"})
		case "/api/system/status":
			calls++
			if r.Header.Get("Authorization") != "Bearer fresh" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired"}`))
				return
			}
			if r.URL.Query().Get("x") != "1" {
				t.Errorf("query lost: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"worker":{"connected":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("AKM_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("AKM_TOKEN", "")
	c := &client{cfg: config{URL: srv.URL, Token: "stale", Username: "admin"}, opts: options{password: "pw", query: []string{"x=1"}}, http: srv.Client()}
	out, _, err := c.do("GET", "/api/system/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"connected":true`) {
		t.Fatalf("unexpected body %s", out)
	}
	if logins != 1 || calls != 2 {
		t.Fatalf("logins=%d calls=%d", logins, calls)
	}
	saved, err := os.ReadFile(os.Getenv("AKM_CONFIG"))
	if err != nil || !strings.Contains(string(saved), `"token": "fresh"`) {
		t.Fatalf("token not saved: %s %v", saved, err)
	}
	if len(c.opts.query) != 1 {
		t.Fatalf("query parameters lost after login: %v", c.opts.query)
	}
}

func TestClientReturnsAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"Incident not found"}`))
	}))
	defer srv.Close()
	c := &client{cfg: config{URL: srv.URL, Token: "t"}, http: srv.Client()}
	_, _, err := c.do("GET", "/api/incidents/nope", nil)
	ae, ok := err.(*apiError)
	if !ok || ae.Status != 404 || !strings.Contains(string(ae.Body), "not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestStringify(t *testing.T) {
	cases := map[any]string{nil: "", "s": "s", float64(3): "3", 2.5: "2.5", true: "yes", false: "no"}
	for in, want := range cases {
		if got := stringify(in); got != want {
			t.Errorf("stringify(%v) = %q, want %q", in, got, want)
		}
	}
	if got := stringify(map[string]any{"a": 1}); got != `{"a":1}` {
		t.Errorf("nested = %q", got)
	}
}
