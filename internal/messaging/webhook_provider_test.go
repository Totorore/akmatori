package messaging

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akmatori/akmatori/internal/database"
)

func webhookChannel(endpoint string, extra database.JSONB) *database.Channel {
	creds := database.JSONB{"url": endpoint}
	for k, v := range extra {
		creds[k] = v
	}
	return &database.Channel{
		UUID:        "chan-uuid",
		ExternalID:  "thread-42",
		DisplayName: "Ops thread",
		Integration: database.Integration{Credentials: creds},
	}
}

func testWebhookProvider() *WebhookProvider {
	p := NewWebhookProvider()
	n := 0
	p.newID = func() string { n++; return "id-" + strings.Repeat("x", n) }
	p.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	return p
}

func TestWebhookProvider_Name(t *testing.T) {
	if got := NewWebhookProvider().Name(); got != database.MessagingProviderWebhook {
		t.Errorf("Name = %q, want %q", got, database.MessagingProviderWebhook)
	}
}

func TestWebhookProvider_PostMessageSignsAndCarriesChannel(t *testing.T) {
	var got webhookPayload
	var gotHeader http.Header
	var rawBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", r.Method)
		}
		rawBody, _ = io.ReadAll(r.Body)
		gotHeader = r.Header.Clone()
		if err := json.Unmarshal(rawBody, &got); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		_, _ = w.Write([]byte(`{"message_id":"receiver-7"}`))
	}))
	defer server.Close()

	ch := webhookChannel(server.URL, database.JSONB{"secret": "s3cret", "auth_token": "tok"})
	posted, err := testWebhookProvider().PostMessage(context.Background(), ch, "**disk full** on web-1")
	if err != nil {
		t.Fatalf("PostMessage error = %v", err)
	}
	if posted.MessageID != "receiver-7" {
		t.Errorf("MessageID = %q, want the receiver's id", posted.MessageID)
	}
	if got.Event != WebhookEventMessage || got.Version != WebhookPayloadVersion {
		t.Errorf("event/version = %q/%d", got.Event, got.Version)
	}
	if got.Channel.ExternalID != "thread-42" || got.Channel.UUID != "chan-uuid" || got.Channel.DisplayName != "Ops thread" {
		t.Errorf("channel = %+v", got.Channel)
	}
	if got.Message == nil || got.Message.Text != "**disk full** on web-1" || got.Message.Format != "markdown" || got.Message.ParentID != "" {
		t.Errorf("message = %+v", got.Message)
	}
	if got.DeliveryID == "" || got.Message.ID == "" {
		t.Errorf("ids missing: %+v", got)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(rawBody)
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); gotHeader.Get("X-Akmatori-Signature") != want {
		t.Errorf("signature = %q, want %q", gotHeader.Get("X-Akmatori-Signature"), want)
	}
	if gotHeader.Get("Authorization") != "Bearer tok" || gotHeader.Get("X-Akmatori-Event") != "message" || gotHeader.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", gotHeader)
	}
}

func TestWebhookProvider_ReplyAndUpdate(t *testing.T) {
	var events []webhookPayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p webhookPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		events = append(events, p)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	p := testWebhookProvider()
	ch := webhookChannel(server.URL, nil)

	reply, err := p.PostThreadReply(context.Background(), ch, "root-1", "progress")
	if err != nil {
		t.Fatalf("PostThreadReply error = %v", err)
	}
	if reply.MessageID == "" || reply.MessageID == "root-1" {
		t.Errorf("reply id = %q", reply.MessageID)
	}
	if err := p.UpdateMessage(context.Background(), ch, "root-1", "final"); err != nil {
		t.Fatalf("UpdateMessage error = %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Event != WebhookEventReply || events[0].Message.ParentID != "root-1" {
		t.Errorf("reply payload = %+v", events[0])
	}
	if events[1].Event != WebhookEventUpdate || events[1].Message.ID != "root-1" || events[1].Message.Text != "final" {
		t.Errorf("update payload = %+v", events[1])
	}
	if _, err := p.PostThreadReply(context.Background(), ch, "", "x"); err == nil {
		t.Error("reply without parent accepted")
	}
	if err := p.UpdateMessage(context.Background(), ch, "", "x"); err == nil {
		t.Error("update without id accepted")
	}
}

func TestWebhookProvider_ReceiverErrorAndRetry(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream down"))
	}))
	defer server.Close()
	p := testWebhookProvider()
	p.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	_, err := p.PostMessage(context.Background(), webhookChannel(server.URL, nil), "hello")
	if err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "upstream down") {
		t.Fatalf("error = %v, want 502 with body", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want one retry after 429", calls)
	}
}

func TestWebhookCredentialsValidation(t *testing.T) {
	cases := map[string]database.JSONB{
		"missing":   {},
		"relative":  {"url": "/hook"},
		"scheme":    {"url": "ftp://x/hook"},
		"no host":   {"url": "http://"},
		"not a str": {"url": 5},
	}
	for name, creds := range cases {
		if _, _, _, err := WebhookCredentials(creds); err == nil {
			t.Errorf("%s: accepted %v", name, creds)
		}
	}
	u, s, tok, err := WebhookCredentials(database.JSONB{"url": " https://relay.example/in ", "secret": " a ", "auth_token": "b"})
	if err != nil || u != "https://relay.example/in" || s != "a" || tok != "b" {
		t.Errorf("got %q %q %q %v", u, s, tok, err)
	}
	if _, err := NewWebhookProvider().PostMessage(context.Background(), webhookChannel("http://127.0.0.1:1", nil), " "); err == nil {
		t.Error("empty text accepted")
	}
}

func TestWebhookProvider_TestCredentials(t *testing.T) {
	var got webhookPayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	account, err := testWebhookProvider().TestCredentials(context.Background(), &database.Integration{Credentials: database.JSONB{"url": server.URL + "/in"}})
	if err != nil {
		t.Fatalf("TestCredentials error = %v", err)
	}
	if got.Event != WebhookEventTest || got.Message != nil {
		t.Errorf("test payload = %+v", got)
	}
	if !strings.Contains(server.URL, account) {
		t.Errorf("account = %q, want the receiver host", account)
	}
}
