// Package events provides an in-process Pub/Sub EventBus and standard outbound
// notification protocol adapters (Notifier).
//
// Design Rationale (Why):
// Decoupling domain state transitions from downstream consumers (audit logging,
// webhook delivery, ntfy alerts, SSE dashboard updates) ensures the deployment
// engine remains unaware of who is listening and never blocks HTTP responses on
// slow external notification endpoints.
//
// Invariants:
//   - Publish dispatches to matching subscribers asynchronously on a bounded goroutine.
//   - Notifier implementations speak standard HTTP/JSON or ntfy protocols without
//     binding to any hard-coded server instance.
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"html-manager/internal/domain"
)

type HandlerFunc func(ctx context.Context, ev domain.Event)

type Bus struct {
	mu     sync.RWMutex
	subs   map[string][]HandlerFunc
	logger *slog.Logger
}

func NewBus(logger *slog.Logger) *Bus {
	return &Bus{
		subs:   make(map[string][]HandlerFunc),
		logger: logger,
	}
}

// Subscribe registers a handler for a specific event type or "*" for all events.
func (b *Bus) Subscribe(topic string, fn HandlerFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[topic] = append(b.subs[topic], fn)
}

func (b *Bus) Publish(ctx context.Context, ev domain.Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	b.mu.RLock()
	handlers := append([]HandlerFunc{}, b.subs[ev.Type]...)
	handlers = append(handlers, b.subs["*"]...)
	b.mu.RUnlock()

	for _, h := range handlers {
		fn := h
		go func() {
			pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			fn(pubCtx, ev)
		}()
	}
}

// NtfyProtocolNotifier implements the standard ntfy HTTP publishing protocol
// without binding to any concrete host until configured.
type NtfyProtocolNotifier struct {
	TopicURL string
	Client   *http.Client
}

func (n *NtfyProtocolNotifier) Provider() string { return "ntfy" }

func (n *NtfyProtocolNotifier) Send(ctx context.Context, msg domain.Notification) error {
	if strings.TrimSpace(n.TopicURL) == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.TopicURL, strings.NewReader(msg.Message))
	if err != nil {
		return err
	}
	if msg.Title != "" {
		req.Header.Set("Title", msg.Title)
	}
	if msg.Priority != "" {
		req.Header.Set("Priority", msg.Priority)
	}
	if len(msg.Tags) > 0 {
		req.Header.Set("Tags", strings.Join(msg.Tags, ","))
	}
	client := n.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("ntfy endpoint returned %d", resp.StatusCode)
	}
	return nil
}

// JSONWebhookNotifier posts standard JSON event payloads to any HTTP webhook receiver.
type JSONWebhookNotifier struct {
	Endpoint string
	Client   *http.Client
}

func (w *JSONWebhookNotifier) Provider() string { return "webhook" }

func (w *JSONWebhookNotifier) Send(ctx context.Context, msg domain.Notification) error {
	if strings.TrimSpace(w.Endpoint) == "" {
		return nil
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := w.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook endpoint returned %d", resp.StatusCode)
	}
	return nil
}
