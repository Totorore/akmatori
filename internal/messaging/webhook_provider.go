package messaging

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
)

// WebhookProvider delivers outbound messages as JSON over HTTP (outbound
// only). It is the generic channel for everything that is not a chat
// product: automation platforms, notification relays, ticketing bridges and
// agent control planes that want Akmatori's findings pushed to them.
//
// Credentials on the Integration: "url" (required, http or https), "secret"
// (optional; the body is signed with HMAC-SHA256 and the hex digest is sent
// as X-Akmatori-Signature) and "auth_token" (optional; sent as
// "Authorization: Bearer <token>"). The Channel external_id is a free-form
// target string that is passed through in the payload, so one endpoint can
// serve several channels (a room, a thread id, a queue name).
//
// Every call posts one JSON document (see webhookPayload). The receiver
// answers 2xx; it may return {"message_id": "..."} to choose the id Akmatori
// uses for later replies and updates, otherwise Akmatori's own id stands.
type WebhookProvider struct {
	botHTTP
	now   func() time.Time
	newID func() string
}

// Event names sent in the payload and in the X-Akmatori-Event header.
const (
	WebhookEventMessage = "message"
	WebhookEventReply   = "reply"
	WebhookEventUpdate  = "update"
	WebhookEventTest    = "test"
)

// WebhookPayloadVersion is bumped when the payload shape changes.
const WebhookPayloadVersion = 1

// NewWebhookProvider returns the production webhook provider.
func NewWebhookProvider() *WebhookProvider {
	return &WebhookProvider{}
}

// Name reports the canonical provider id.
func (p *WebhookProvider) Name() database.MessagingProvider {
	return database.MessagingProviderWebhook
}

// webhookPayload is the JSON document posted for every event.
type webhookPayload struct {
	Version    int                   `json:"version"`
	Event      string                `json:"event"`
	DeliveryID string                `json:"delivery_id"`
	SentAt     time.Time             `json:"sent_at"`
	Channel    webhookPayloadChannel `json:"channel"`
	Message    *webhookPayloadMsg    `json:"message,omitempty"`
}

type webhookPayloadChannel struct {
	UUID        string `json:"uuid,omitempty"`
	ExternalID  string `json:"external_id"`
	DisplayName string `json:"display_name,omitempty"`
}

type webhookPayloadMsg struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id,omitempty"`
	Text     string `json:"text"`
	Format   string `json:"format"`
}

// webhookTarget is one resolved endpoint.
type webhookTarget struct {
	url       string
	secret    string
	authToken string
}

// WebhookCredentials reads and validates the webhook credentials of an
// integration. Exported so the API can validate on create.
func WebhookCredentials(creds database.JSONB) (endpoint, secret, authToken string, err error) {
	raw, _ := creds["url"].(string)
	endpoint = strings.TrimSpace(raw)
	if endpoint == "" {
		return "", "", "", errors.New("credentials.url is required for webhook integrations")
	}
	u, perr := url.Parse(endpoint)
	if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", "", errors.New("credentials.url must be an absolute http or https URL")
	}
	secret, _ = creds["secret"].(string)
	authToken, _ = creds["auth_token"].(string)
	return endpoint, strings.TrimSpace(secret), strings.TrimSpace(authToken), nil
}

func (p *WebhookProvider) targetFor(channel *database.Channel) (webhookTarget, error) {
	if channel == nil {
		return webhookTarget{}, errors.New("webhook: channel is nil")
	}
	integration, err := p.integrationFor(channel)
	if err != nil {
		return webhookTarget{}, fmt.Errorf("webhook: %w", err)
	}
	endpoint, secret, token, err := WebhookCredentials(integration.Credentials)
	if err != nil {
		return webhookTarget{}, fmt.Errorf("webhook: %w", err)
	}
	return webhookTarget{url: endpoint, secret: secret, authToken: token}, nil
}

func (p *WebhookProvider) timeNow() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now().UTC()
}

func (p *WebhookProvider) id() string {
	if p.newID != nil {
		return p.newID()
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

// webhookError is a non-2xx answer from the receiver.
type webhookError struct {
	Status int
	Body   string
}

func (e *webhookError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("webhook receiver answered %d", e.Status)
	}
	return fmt.Sprintf("webhook receiver answered %d: %s", e.Status, e.Body)
}

// deliver signs and posts one payload. It returns the message id the receiver
// chose, or "" when it did not choose one. A 429 is retried once.
func (p *WebhookProvider) deliver(ctx context.Context, target webhookTarget, payload webhookPayload) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("webhook: encode payload: %w", err)
	}
	headers := map[string]string{
		"X-Akmatori-Event":    payload.Event,
		"X-Akmatori-Delivery": payload.DeliveryID,
		"User-Agent":          "Akmatori-Webhook/1",
	}
	if target.secret != "" {
		mac := hmac.New(sha256.New, []byte(target.secret))
		mac.Write(body)
		headers["X-Akmatori-Signature"] = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	if target.authToken != "" {
		headers["Authorization"] = "Bearer " + target.authToken
	}
	resp, err := p.withRateLimitRetry(ctx, func() (*botResponse, time.Duration, error) {
		r, err := p.doJSON(ctx, http.MethodPost, target.url, headers, json.RawMessage(body))
		if err != nil {
			return nil, 0, fmt.Errorf("webhook: %w", err)
		}
		return r, retryAfterOf(r.header), nil
	})
	if err != nil {
		return "", err
	}
	if resp.status < 200 || resp.status > 299 {
		return "", &webhookError{Status: resp.status, Body: truncateBody(resp.body, 200)}
	}
	var ack struct {
		MessageID string `json:"message_id"`
	}
	if len(resp.body) > 0 && json.Unmarshal(resp.body, &ack) == nil {
		return strings.TrimSpace(ack.MessageID), nil
	}
	return "", nil
}

// retryAfterOf reads a Retry-After header given in seconds.
func retryAfterOf(h http.Header) time.Duration {
	if h == nil {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return 0
}

func truncateBody(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func (p *WebhookProvider) post(ctx context.Context, channel *database.Channel, event, parentID, messageID, text string) (*PostedMessage, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("webhook: message text is empty")
	}
	target, err := p.targetFor(channel)
	if err != nil {
		return nil, err
	}
	if messageID == "" {
		messageID = p.id()
	}
	payload := webhookPayload{
		Version:    WebhookPayloadVersion,
		Event:      event,
		DeliveryID: p.id(),
		SentAt:     p.timeNow(),
		Channel:    webhookPayloadChannel{UUID: channel.UUID, ExternalID: channel.ExternalID, DisplayName: channel.DisplayName},
		Message:    &webhookPayloadMsg{ID: messageID, ParentID: parentID, Text: text, Format: "markdown"},
	}
	chosen, err := p.deliver(ctx, target, payload)
	if err != nil {
		return nil, err
	}
	if chosen != "" && event != WebhookEventUpdate {
		messageID = chosen
	}
	return &PostedMessage{MessageID: messageID}, nil
}

// PostMessage posts a top-level message. The returned MessageID is the
// receiver's choice when it answered with one, else a fresh id.
func (p *WebhookProvider) PostMessage(ctx context.Context, channel *database.Channel, text string) (*PostedMessage, error) {
	return p.post(ctx, channel, WebhookEventMessage, "", "", text)
}

// PostThreadReply posts a message that belongs to parentMessageID.
func (p *WebhookProvider) PostThreadReply(ctx context.Context, channel *database.Channel, parentMessageID, text string) (*PostedMessage, error) {
	if parentMessageID == "" {
		return nil, errors.New("webhook: parent message id is required for thread reply")
	}
	return p.post(ctx, channel, WebhookEventReply, parentMessageID, "", text)
}

// UpdateMessage sends the new text of an earlier message; the receiver
// decides whether to edit in place or append.
func (p *WebhookProvider) UpdateMessage(ctx context.Context, channel *database.Channel, messageID, text string) error {
	if messageID == "" {
		return errors.New("webhook: message id is required for update")
	}
	_, err := p.post(ctx, channel, WebhookEventUpdate, "", messageID, text)
	return err
}

// TestCredentials posts a test event and reports the receiver's host.
func (p *WebhookProvider) TestCredentials(ctx context.Context, integration *database.Integration) (string, error) {
	if integration == nil {
		return "", errors.New("webhook: integration is nil")
	}
	endpoint, secret, token, err := WebhookCredentials(integration.Credentials)
	if err != nil {
		return "", err
	}
	payload := webhookPayload{
		Version:    WebhookPayloadVersion,
		Event:      WebhookEventTest,
		DeliveryID: p.id(),
		SentAt:     p.timeNow(),
		Channel:    webhookPayloadChannel{ExternalID: "test"},
	}
	if _, err := p.deliver(ctx, webhookTarget{url: endpoint, secret: secret, authToken: token}, payload); err != nil {
		return "", err
	}
	u, _ := url.Parse(endpoint)
	return u.Host, nil
}
