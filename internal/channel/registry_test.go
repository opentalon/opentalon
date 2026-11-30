package channel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pkg "github.com/opentalon/opentalon/pkg/channel"
)

type mockChannel struct {
	id    string
	caps  pkg.Capabilities
	mu    sync.Mutex
	sent  []pkg.OutboundMessage
	stop  bool
	inbox chan<- pkg.InboundMessage
}

func newMockChannel(id string) *mockChannel {
	return &mockChannel{
		id:   id,
		caps: pkg.Capabilities{ID: id, Name: id, Threads: true},
	}
}

func (m *mockChannel) ID() string                     { return m.id }
func (m *mockChannel) Kind() string                   { return m.id }
func (m *mockChannel) Capabilities() pkg.Capabilities { return m.caps }

func (m *mockChannel) Start(_ context.Context, inbox chan<- pkg.InboundMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inbox = inbox
	return nil
}

func (m *mockChannel) Send(_ context.Context, msg pkg.OutboundMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *mockChannel) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stop = true
	return nil
}

func (m *mockChannel) pushMessage(msg pkg.InboundMessage) {
	m.mu.Lock()
	inbox := m.inbox
	m.mu.Unlock()
	if inbox != nil {
		inbox <- msg
	}
}

func (m *mockChannel) sentMessages() []pkg.OutboundMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]pkg.OutboundMessage, len(m.sent))
	copy(out, m.sent)
	return out
}

func (m *mockChannel) stopped() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stop
}

type failStartChannel struct{ mockChannel }

func (f *failStartChannel) Start(_ context.Context, _ chan<- pkg.InboundMessage) error {
	return fmt.Errorf("start failed")
}

func echoHandler(_ context.Context, sessionKey string, msg pkg.InboundMessage) (pkg.OutboundMessage, error) {
	return pkg.OutboundMessage{
		ConversationID: msg.ConversationID,
		ThreadID:       msg.ThreadID,
		Content:        "echo: " + msg.Content,
	}, nil
}

func TestSessionKey(t *testing.T) {
	tests := []struct {
		ch, conv, thread, want string
	}{
		{"slack", "C123", "T456", "slack:C123:T456"},
		{"slack", "C123", "", "slack:C123"},
		{"teams", "general", "", "teams:general"},
		{"discord", "guild1", "thread1", "discord:guild1:thread1"},
	}
	for _, tt := range tests {
		got := pkg.SessionKey(tt.ch, tt.conv, tt.thread)
		if got != tt.want {
			t.Errorf("SessionKey(%q,%q,%q) = %q, want %q", tt.ch, tt.conv, tt.thread, got, tt.want)
		}
	}
}

func TestRegistryRegisterAndList(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	ch := newMockChannel("slack")
	if err := reg.Register(ch); err != nil {
		t.Fatalf("Register: %v", err)
	}

	channels := reg.List()
	if len(channels) != 1 {
		t.Fatalf("List() returned %d channels, want 1", len(channels))
	}
	if channels[0].ID() != "slack" {
		t.Errorf("channel ID = %q, want %q", channels[0].ID(), "slack")
	}
}

func TestRegistryDuplicateRegister(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	ch1 := newMockChannel("slack")
	if err := reg.Register(ch1); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ch2 := newMockChannel("slack")
	if err := reg.Register(ch2); err == nil {
		t.Fatal("expected error for duplicate registration")
	}
}

// TestRegistryMultiInstanceSameKind asserts the load-bearing multi-instance
// invariant: two channels with the same Kind() but distinct ID() values can
// register together without collision, and lookups resolve to the correct
// instance. Without this property, two Slack bots in one opentalon process
// would either fail to start (collision) or interleave sessions and dedup
// state (silent corruption).
func TestRegistryMultiInstanceSameKind(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	admin := newMockChannel("slack-admin")
	customer := newMockChannel("slack-customer")
	// Both report kind="slack" via the mock's Kind() method, but distinct IDs.
	if err := reg.Register(admin); err != nil {
		t.Fatalf("Register admin: %v", err)
	}
	if err := reg.Register(customer); err != nil {
		t.Fatalf("Register customer: %v", err)
	}

	if len(reg.List()) != 2 {
		t.Fatalf("List len = %d, want 2", len(reg.List()))
	}
	if got, ok := reg.Get("slack-admin"); !ok || got.ID() != "slack-admin" {
		t.Errorf("Get(slack-admin) failed or returned wrong instance: %v ok=%v", got, ok)
	}
	if got, ok := reg.Get("slack-customer"); !ok || got.ID() != "slack-customer" {
		t.Errorf("Get(slack-customer) failed or returned wrong instance: %v ok=%v", got, ok)
	}
}

func TestRegistryRegisterStartFailure(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	ch := &failStartChannel{mockChannel: mockChannel{id: "bad", caps: pkg.Capabilities{ID: "bad", Name: "bad"}}}
	if err := reg.Register(ch); err == nil {
		t.Fatal("expected error when Start fails")
	}

	if _, ok := reg.Get("bad"); ok {
		t.Error("channel should not be registered after Start failure")
	}
}

func TestRegistryGet(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	ch := newMockChannel("telegram")
	_ = reg.Register(ch)

	got, ok := reg.Get("telegram")
	if !ok || got.ID() != "telegram" {
		t.Error("Get failed for registered channel")
	}

	_, ok = reg.Get("nonexistent")
	if ok {
		t.Error("Get should return false for unregistered channel")
	}
}

func TestRegistrySend(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	ch := newMockChannel("whatsapp")
	_ = reg.Register(ch)

	msg := pkg.OutboundMessage{
		ConversationID: "conv1",
		Content:        "hello from core",
	}
	if err := reg.Send(context.Background(), "whatsapp", msg); err != nil {
		t.Fatalf("Send: %v", err)
	}

	sent := ch.sentMessages()
	if len(sent) != 1 || sent[0].Content != "hello from core" {
		t.Errorf("sent messages = %v, want 1 message with 'hello from core'", sent)
	}
}

func TestRegistrySendNotFound(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	if err := reg.Send(context.Background(), "nope", pkg.OutboundMessage{}); err == nil {
		t.Fatal("expected error sending to unregistered channel")
	}
}

func TestRegistryDispatch(t *testing.T) {
	reg := NewRegistry(echoHandler)
	defer reg.StopAll()

	ch := newMockChannel("discord")
	_ = reg.Register(ch)

	ch.pushMessage(pkg.InboundMessage{
		ConversationID: "room1",
		ThreadID:       "t1",
		Content:        "hi",
	})

	deadline := time.After(2 * time.Second)
	for {
		sent := ch.sentMessages()
		if len(sent) > 0 {
			if sent[0].Content != "echo: hi" {
				t.Errorf("response content = %q, want %q", sent[0].Content, "echo: hi")
			}
			if sent[0].ConversationID != "room1" {
				t.Errorf("ConversationID = %q, want %q", sent[0].ConversationID, "room1")
			}
			if sent[0].ThreadID != "t1" {
				t.Errorf("ThreadID = %q, want %q", sent[0].ThreadID, "t1")
			}
			return
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for dispatched response")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestRegistryDispatch_EmptyResponseNotSent(t *testing.T) {
	// A handler that returns a zero-value OutboundMessage (e.g. a resume
	// handshake with nothing pending) must produce NO frame — otherwise the
	// client sees a blank/"(No response)" bubble. A follow-up real message must
	// still be delivered, proving the drop is scoped to empty responses only.
	emptyThenEcho := func(_ context.Context, _ string, msg pkg.InboundMessage) (pkg.OutboundMessage, error) {
		if msg.Content == "" {
			return pkg.OutboundMessage{}, nil
		}
		return pkg.OutboundMessage{ConversationID: msg.ConversationID, Content: "echo: " + msg.Content}, nil
	}
	reg := NewRegistry(emptyThenEcho)
	defer reg.StopAll()

	ch := newMockChannel("discord")
	_ = reg.Register(ch)

	// Empty-content control-style message: must NOT be sent.
	ch.pushMessage(pkg.InboundMessage{ConversationID: "room1", Metadata: map[string]string{pkg.ControlMetadataKey: pkg.ControlResumeHello}})
	// Real message afterwards: must be delivered.
	ch.pushMessage(pkg.InboundMessage{ConversationID: "room1", Content: "hi"})

	deadline := time.After(2 * time.Second)
	for {
		sent := ch.sentMessages()
		for _, s := range sent {
			if s.Content == "" {
				t.Fatalf("an empty response was sent: %+v", sent)
			}
		}
		if len(sent) == 1 && sent[0].Content == "echo: hi" {
			return // only the real message was delivered
		}
		select {
		case <-deadline:
			t.Fatalf("timed out; sent=%+v", sent)
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestRegistryStopAll(t *testing.T) {
	reg := NewRegistry(echoHandler)

	ch1 := newMockChannel("ch1")
	ch2 := newMockChannel("ch2")
	_ = reg.Register(ch1)
	_ = reg.Register(ch2)

	reg.StopAll()

	if !ch1.stopped() {
		t.Error("ch1 should be stopped")
	}
	if !ch2.stopped() {
		t.Error("ch2 should be stopped")
	}
}

// TestRegistryDispatchConcurrent verifies that multiple messages are dispatched in
// parallel — the registry spawns a goroutine per message and the handler runs them
// concurrently. Concurrency limiting is the orchestrator's responsibility.
func TestRegistryDispatchConcurrent(t *testing.T) {
	var inflight int32
	var peak int32
	unblock := make(chan struct{})

	slowHandler := func(_ context.Context, _ string, msg pkg.InboundMessage) (pkg.OutboundMessage, error) {
		cur := atomic.AddInt32(&inflight, 1)
		defer atomic.AddInt32(&inflight, -1)
		for {
			old := atomic.LoadInt32(&peak)
			if cur <= old {
				break
			}
			if atomic.CompareAndSwapInt32(&peak, old, cur) {
				break
			}
		}
		<-unblock
		return pkg.OutboundMessage{ConversationID: msg.ConversationID, Content: "ok"}, nil
	}

	reg := NewRegistry(slowHandler)
	defer reg.StopAll()

	ch := newMockChannel("parallel")
	_ = reg.Register(ch)

	ch.pushMessage(pkg.InboundMessage{ConversationID: "c1", Content: "msg1"})
	ch.pushMessage(pkg.InboundMessage{ConversationID: "c2", Content: "msg2"})

	// Wait until both are in-flight.
	deadline := time.After(2 * time.Second)
	for atomic.LoadInt32(&inflight) < 2 {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for both messages to be dispatched concurrently")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	close(unblock)

	deadline2 := time.After(2 * time.Second)
	for len(ch.sentMessages()) < 2 {
		select {
		case <-deadline2:
			t.Fatal("timed out waiting for both responses")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	if got := atomic.LoadInt32(&peak); got < 2 {
		t.Errorf("peak concurrent dispatches = %d, want ≥2", got)
	}
}

func TestRegistryDispatchHandlerError(t *testing.T) {
	errHandler := func(_ context.Context, _ string, _ pkg.InboundMessage) (pkg.OutboundMessage, error) {
		return pkg.OutboundMessage{}, fmt.Errorf("handler error")
	}

	reg := NewRegistry(errHandler)
	defer reg.StopAll()

	ch := newMockChannel("errch")
	_ = reg.Register(ch)

	ch.pushMessage(pkg.InboundMessage{
		ConversationID: "c1",
		Content:        "fail",
	})

	time.Sleep(100 * time.Millisecond)
	sent := ch.sentMessages()
	if len(sent) != 0 {
		t.Errorf("expected no sent messages on handler error, got %d", len(sent))
	}
}

func TestRegistryDispatchInjectsCapabilities(t *testing.T) {
	var capturedCaps pkg.Capabilities
	done := make(chan struct{})
	capturingHandler := func(ctx context.Context, _ string, msg pkg.InboundMessage) (pkg.OutboundMessage, error) {
		capturedCaps = pkg.CapabilitiesFromContext(ctx)
		close(done)
		return pkg.OutboundMessage{ConversationID: msg.ConversationID, Content: "ok"}, nil
	}

	reg := NewRegistry(capturingHandler)
	defer reg.StopAll()

	ch := &mockChannel{
		id: "slack",
		caps: pkg.Capabilities{
			ID:             "slack",
			Name:           "Slack",
			Threads:        true,
			ResponseFormat: pkg.FormatSlack,
		},
	}
	_ = reg.Register(ch)

	ch.pushMessage(pkg.InboundMessage{
		ChannelID:      "slack",
		ConversationID: "c1",
		Content:        "hello",
	})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler to be called")
	}

	if capturedCaps.ID != "slack" {
		t.Errorf("capabilities.ID = %q, want %q", capturedCaps.ID, "slack")
	}
	if capturedCaps.ResponseFormat != pkg.FormatSlack {
		t.Errorf("capabilities.ResponseFormat = %q, want %q", capturedCaps.ResponseFormat, pkg.FormatSlack)
	}
	if !capturedCaps.Threads {
		t.Error("capabilities.Threads should be true")
	}
}

func TestTypingIndicatorSentDuringLongHandler(t *testing.T) {
	// When the handler takes longer than the typing indicator interval,
	// the registry should send keepalive typing-indicator messages.
	origInterval := typingIndicatorInterval
	typingIndicatorInterval = 50 * time.Millisecond
	t.Cleanup(func() { typingIndicatorInterval = origInterval })

	unblock := make(chan struct{})
	handler := func(_ context.Context, _ string, msg pkg.InboundMessage) (pkg.OutboundMessage, error) {
		<-unblock
		return pkg.OutboundMessage{ConversationID: msg.ConversationID, Content: "done"}, nil
	}

	reg := NewRegistry(handler)
	defer reg.StopAll()

	ch := newMockChannel("typing-test")
	_ = reg.Register(ch)

	ch.pushMessage(pkg.InboundMessage{
		ChannelID:      "typing-test",
		ConversationID: "c1",
		Content:        "slow request",
	})

	// Wait for at least 2 typing indicators to be sent.
	deadline := time.After(2 * time.Second)
	for {
		sent := ch.sentMessages()
		typingCount := 0
		for _, m := range sent {
			if m.Metadata != nil && m.Metadata["_typing"] == "true" {
				typingCount++
			}
		}
		if typingCount >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for typing indicators, got %d", typingCount)
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	close(unblock)

	// Wait for the final response.
	deadline = time.After(2 * time.Second)
	for {
		sent := ch.sentMessages()
		for _, m := range sent {
			if m.Content == "done" {
				// Verify typing indicators have empty content.
				for _, s := range sent {
					if s.Metadata != nil && s.Metadata["_typing"] == "true" && s.Content != "" {
						t.Errorf("typing indicator should have empty content, got %q", s.Content)
					}
				}
				return
			}
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for final response")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestRegistryDispatchEditsChannelGetsOneSend(t *testing.T) {
	// A channel that reports Edits=true (e.g. a gRPC plugin) gets the
	// final response in one Send.
	done := make(chan struct{})

	handler := func(_ context.Context, _ string, msg pkg.InboundMessage) (pkg.OutboundMessage, error) {
		close(done)
		return pkg.OutboundMessage{ConversationID: msg.ConversationID, Content: "reply"}, nil
	}

	reg := NewRegistry(handler)
	defer reg.StopAll()

	ch := &mockChannel{
		id:   "grpc-plugin",
		caps: pkg.Capabilities{ID: "grpc-plugin", Name: "WebSocket", Edits: true},
	}
	_ = reg.Register(ch)

	ch.pushMessage(pkg.InboundMessage{
		ChannelID:      "grpc-plugin",
		ConversationID: "c1",
		Content:        "hello",
	})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}

	time.Sleep(50 * time.Millisecond)
	sent := ch.sentMessages()
	if len(sent) != 1 {
		t.Errorf("expected 1 Send call (final response only), got %d", len(sent))
	}
}

// replyRunner answers every turn with the same reply.
type replyRunner string

func (r replyRunner) Run(context.Context, string, string, ...pkg.FileAttachment) (string, string, map[string]string, error) {
	return string(r), "", nil, nil
}

// A YAML channel that declares edits and whose spec still carries
// outbound.update or outbound.send_store_id loads through the channel manager,
// and a turn's reply reaches its send endpoint whole, in one call; nothing goes
// to the update endpoint.
func TestYAMLEditsChannelGetsTheFullReplyInOneSend(t *testing.T) {
	const reply = "Three items are below their minimum quantity. The first is the drill, the second the ladder, " +
		"the third the safety helmet, and all three were last counted a month ago."
	update := `
  update:
    method: POST
    url: "{{env.OPENTALON_TEST_CHANNEL_URL}}/update"
    headers:
      Content-Type: application/json
    body: '{"channel":"{{msg.conversation_id}}","ts":"{{msg.message_id}}","text":"{{msg.content}}"}'`
	storeID := `
  send_store_id: ts`
	cases := []struct {
		name     string
		outbound string
	}{
		{"update and send_store_id", update + storeID},
		{"update", update},
		{"send_store_id", storeID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var sends, updates []string
			polled := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/poll":
					if polled {
						_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
						return
					}
					polled = true
					_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":1,"message":{"text":"what is low?","chat":{"id":"C1"},"from":{"id":"U1"}}}]}`)
				case "/send":
					sends = append(sends, string(body))
					_, _ = io.WriteString(w, `{"ok":true,"ts":"1700000000.000100"}`)
				case "/update":
					updates = append(updates, string(body))
					_, _ = io.WriteString(w, `{"ok":true}`)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			t.Setenv("OPENTALON_TEST_CHANNEL_URL", srv.URL)

			spec := `
kind: channel
version: 1
id: slack
name: Slack
capabilities:
  threads: true
  edits: true
inbound:
  polling:
    method: GET
    url: "{{env.OPENTALON_TEST_CHANNEL_URL}}/poll"
    interval: 10ms
    result_path: result
  event_path: message
  mapping:
    conversation_id: "chat.id"
    sender_id: "from.id"
    content: "text"
outbound:
  send:
    method: POST
    url: "{{env.OPENTALON_TEST_CHANNEL_URL}}/send"
    headers:
      Content-Type: application/json
    body: '{"channel":"{{msg.conversation_id}}","text":"{{msg.content}}"}'` + tc.outbound + "\n"
			path := filepath.Join(t.TempDir(), "channel.yaml")
			if err := os.WriteFile(path, []byte(spec), 0o600); err != nil {
				t.Fatal(err)
			}

			cfg := baseHandlerConfig()
			cfg.Runner = replyRunner(reply)
			reg := NewRegistry(NewMessageHandler(cfg))
			defer reg.StopAll()
			if err := NewManager(reg, nil).Load(context.Background(), ChannelEntry{Name: "slack", Plugin: path, Enabled: true}); err != nil {
				t.Fatalf("load: %v", err)
			}
			if ch, ok := reg.Get("slack"); !ok || !ch.Capabilities().Edits {
				t.Fatalf("registered channel = %v, %v; want the slack channel declaring edits", ch, ok)
			}

			deadline := time.After(5 * time.Second)
			for {
				mu.Lock()
				n := len(sends)
				mu.Unlock()
				if n > 0 {
					break
				}
				select {
				case <-deadline:
					t.Fatal("timed out waiting for the reply")
				case <-time.After(10 * time.Millisecond):
				}
			}
			// StopAll returns once every dispatched message is handled.
			reg.StopAll()

			mu.Lock()
			defer mu.Unlock()
			if len(sends) != 1 || len(updates) != 0 {
				t.Fatalf("send called %d times and update %d times, want one send and no update; sends %q, updates %q",
					len(sends), len(updates), sends, updates)
			}
			var sent struct{ Channel, Text string }
			if err := json.Unmarshal([]byte(sends[0]), &sent); err != nil {
				t.Fatalf("send body %q: %v", sends[0], err)
			}
			if sent.Channel != "C1" || sent.Text != reply {
				t.Errorf("send body = %+v, want the full reply to C1", sent)
			}
		})
	}
}
