// Package viewer owns one viewer's connection, independently of the window or
// browser cookie that owns the session. Update checks have a separate service
// and never receive these credentials.
package viewer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/the-fabri/consortium-viewer/internal/protocol"
	"github.com/the-fabri/consortium-viewer/internal/upstream"
)

const defaultHost = "http://127.0.0.1:7477"

// Reply keeps host rejection distinct from uncertain transport failure.
// Body is a typed local response or validated JSON from the host.
type Reply struct {
	Status int `json:"status"`
	Body   any `json:"body"`
}

func failure(status int, message string) Reply {
	return Reply{status, protocol.APIError{Error: message}}
}

func changed() Reply {
	return failure(http.StatusConflict, "Connection changed. Reload to use the current connection.")
}

type Credentials struct {
	Host string `json:"host"`
	Key  string `json:"key"`
}

type Status struct {
	Connected      bool   `json:"connected"`
	Host           string `json:"host,omitempty"`
	DefaultHost    string `json:"default_host"`
	Generation     string `json:"generation,omitempty"`
	CanParticipate *bool  `json:"can_participate,omitempty"`
}

type connection struct {
	client         *upstream.Client
	generation     string
	lifetime       context.Context
	cancel         context.CancelFunc
	canParticipate *bool // protected by Session.mu
}

type Session struct {
	mu       sync.Mutex
	lifetime context.Context
	current  *connection
}

func New(lifetime context.Context) *Session {
	return &Session{lifetime: lifetime}
}

func (s *Session) matches(generation string) bool {
	if s.current == nil {
		return generation == ""
	}
	return s.current.generation == generation
}

func (s *Session) status() Reply {
	status := Status{DefaultHost: defaultHost}
	if c := s.current; c != nil {
		status.Connected = true
		status.Host = c.client.BaseURL()
		status.Generation = c.generation
		status.CanParticipate = c.canParticipate
	}
	return Reply{http.StatusOK, status}
}

// Status permits a fresh page to resume. Bound pages must still match.
func (s *Session) Status(generation string) Reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation != "" && !s.matches(generation) {
		return changed()
	}
	return s.status()
}

func (s *Session) Connect(generation string, credentials Credentials) Reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.matches(generation) || s.lifetime.Err() != nil {
		return changed()
	}
	client, err := upstream.NewClient(credentials.Host, credentials.Key)
	if err != nil {
		return failure(http.StatusBadRequest, err.Error())
	}
	if s.current != nil {
		s.current.cancel()
	}
	ctx, cancel := context.WithCancel(s.lifetime)
	var token [16]byte
	rand.Read(token[:])
	s.current = &connection{client: client, generation: hex.EncodeToString(token[:]), lifetime: ctx, cancel: cancel}
	return s.status()
}

func (s *Session) Disconnect(generation string) Reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.matches(generation) {
		return changed()
	}
	if s.current == nil {
		return noSession()
	}
	s.current.cancel()
	s.current = nil
	return Reply{http.StatusOK, map[string]bool{"disconnected": true}}
}

func noSession() Reply {
	return failure(http.StatusUnauthorized, "no active connection session")
}

// Capture an immutable connection. Never hold the lock across network I/O or
// look up the current client again when an old request resumes.
func (s *Session) lookup(generation string, participate bool) (*connection, Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.matches(generation) {
		return nil, changed()
	}
	c := s.current
	if c == nil {
		return nil, noSession()
	}
	if participate && (c.canParticipate == nil || !*c.canParticipate) {
		return nil, failure(http.StatusUnauthorized, "this connection has not been granted participation")
	}
	return c, Reply{}
}

func (c *connection) requestContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(c.lifetime, cancel)
	if c.lifetime.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

func (c *connection) post(parent context.Context, path string, request any) Reply {
	ctx, cancel := c.requestContext(parent)
	defer cancel()
	status, _, body, err := c.client.PostJSON(ctx, path, request)
	if err != nil {
		// The host may already have accepted a write. Never replay it here.
		return failure(http.StatusBadGateway, err.Error())
	}
	if status >= 400 {
		return failure(status, protocol.ExtractErrorMessage(body, http.StatusText(status)))
	}
	if !json.Valid(body) {
		return failure(http.StatusBadGateway, "upstream returned invalid or empty JSON")
	}
	return Reply{status, json.RawMessage(body)}
}

func (s *Session) History(ctx context.Context, generation string, req protocol.ObserveHistoryRequest) Reply {
	c, rejected := s.lookup(generation, false)
	if c == nil {
		return rejected
	}
	if strings.TrimSpace(req.Connection) == "" {
		return failure(http.StatusBadRequest, "connection is required")
	}
	if req.Limit <= 0 || req.Limit > 32 {
		req.Limit = 32
	}
	req.Action = "history"
	return c.post(ctx, "/v2/observe", req)
}

func (s *Session) Participate(ctx context.Context, generation string, req protocol.ParticipantActionRequest) Reply {
	c, rejected := s.lookup(generation, true)
	if c == nil {
		return rejected
	}
	switch req.Action {
	case "whoami", "join":
	case "leave", "inbox", "ack", "send", "reply":
		if strings.TrimSpace(req.MemberID) == "" {
			return failure(http.StatusBadRequest, "member_id is required for this action")
		}
	default:
		return failure(http.StatusBadRequest, "unsupported participation action")
	}
	if req.Action == "send" && strings.TrimSpace(req.ToID) == "" {
		return failure(http.StatusBadRequest, "to_id is required for send")
	}
	return c.post(ctx, "/v2/participate", req)
}
