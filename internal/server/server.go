package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/the-fabri/consortium-viewer/internal/protocol"
	"github.com/the-fabri/consortium-viewer/internal/upstream"
)

const (
	sessionCookieName = "cstm_viewer_sid"
	generationHeader  = "X-Viewer-Generation"
	maxRequestBody    = 2 << 20 // 2 MiB
)

type viewerSession struct {
	id                  string
	client              *upstream.Client
	generation          string // public precondition; the HttpOnly cookie is still required
	mu                  sync.Mutex
	canParticipateKnown bool
	canParticipate      bool
	lifetime            context.Context
	close               context.CancelFunc
}

func (vs *viewerSession) setCanParticipate(v bool) {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	vs.canParticipateKnown = true
	vs.canParticipate = v
}

func (vs *viewerSession) participationState() (known bool, allowed bool) {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	return vs.canParticipateKnown, vs.canParticipate
}

// Server serves the static web viewer and proxies authenticated v2 API calls
// over loopback without exposing upstream bearer keys or forwarding browser Origins.
type Server struct {
	fileServer http.Handler
	mu         sync.RWMutex
	sessions   map[string]*viewerSession
}

// New creates a new local viewer HTTP handler.
func New(staticFS fs.FS) *Server {
	var fileHandler http.Handler
	if staticFS != nil {
		fileHandler = http.FileServer(http.FS(staticFS))
	}
	return &Server{
		fileServer: fileHandler,
		sessions:   make(map[string]*viewerSession),
	}
}

// Close cancels all active upstream observation streams.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		sess.close()
		delete(s.sessions, id)
	}
}

// ServeHTTP enforces loopback Host & same-origin checks before routing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setCommonSecurityHeaders(w)

	if !isAllowedLoopbackHostHeader(r.Host) {
		writeJSONError(w, http.StatusForbidden, "invalid Host header; loopback access only")
		return
	}

	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Cache-Control", "no-store")
		if !isAllowedSameOriginRequest(r) {
			writeJSONError(w, http.StatusForbidden, "cross-origin API access is forbidden")
			return
		}
		s.routeAPI(w, r)
		return
	}

	if s.fileServer == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	s.fileServer.ServeHTTP(w, r)
}

func (s *Server) routeAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/session":
		switch r.Method {
		case http.MethodGet:
			s.handleGetSession(w, r)
		case http.MethodPost:
			s.handleCreateSession(w, r)
		case http.MethodDelete:
			s.handleDeleteSession(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "/api/observe/stream":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "GET required for SSE stream")
			return
		}
		s.handleObserveStream(w, r)
	case "/api/observe/history":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		s.handleObserveHistory(w, r)
	case "/api/participate":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		s.handleParticipation(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, "unknown API route")
	}
}

type sessionStatusResponse struct {
	Connected      bool   `json:"connected"`
	Host           string `json:"host,omitempty"`
	DefaultHost    string `json:"default_host"`
	Generation     string `json:"generation,omitempty"`
	CanParticipate *bool  `json:"can_participate,omitempty"`
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	resp := sessionStatusResponse{
		Connected:   false,
		DefaultHost: "http://127.0.0.1:7477",
	}
	sess := s.lookupSession(r)
	// A fresh page can resume its cookie. A tab already bound to a connection
	// must not read the status of an unrelated replacement.
	if r.Header.Get(generationHeader) != "" && !matchesGeneration(sess, r) {
		sessionChanged(w)
		return
	}
	if sess != nil {
		resp.Connected = true
		resp.Generation = sess.generation
		resp.Host = sess.client.BaseURL()
		if known, allowed := sess.participationState(); known {
			resp.CanParticipate = &allowed
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type createSessionRequest struct {
	Host string `json:"host"`
	Key  string `json:"key"`
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req createSessionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	client, err := upstream.NewClient(req.Host, req.Key)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// A tab that still shows an old session must not replace a newer
	// one just because the browser has already installed its cookie.
	previous := s.lookupSession(r)
	if !matchesGeneration(previous, r) {
		sessionChanged(w)
		return
	}
	sid := randomToken(32)
	lifetime, closeSession := context.WithCancel(context.Background())
	sess := &viewerSession{
		id:         sid,
		generation: randomToken(16),
		client:     client,
		lifetime:   lifetime,
		close:      closeSession,
	}
	s.mu.Lock()
	if previous != nil {
		if s.sessions[previous.id] != previous {
			s.mu.Unlock()
			closeSession()
			sessionChanged(w)
			return
		}
		delete(s.sessions, previous.id)
		previous.close()
	}
	s.sessions[sid] = sess
	s.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})

	writeJSON(w, http.StatusOK, sessionStatusResponse{
		Connected:   true,
		Generation:  sess.generation,
		Host:        client.BaseURL(),
		DefaultHost: "http://127.0.0.1:7477",
	})
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	s.mu.Lock()
	if s.sessions[sess.id] != sess {
		s.mu.Unlock()
		sessionChanged(w)
		return
	}
	delete(s.sessions, sess.id)
	s.mu.Unlock()
	sess.close()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"disconnected": true})
}

func (s *Server) handleObserveStream(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// Cancellation is sticky even if the session ends between lookup and registration.
	detach := context.AfterFunc(sess.lifetime, cancel)
	defer detach()

	resp, err := sess.client.OpenObserveStream(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		status := http.StatusBadGateway
		if errors.Is(err, upstream.ErrRedirectBlocked) {
			status = http.StatusBadGateway
		}
		writeJSONError(w, status, err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		msg := protocol.ExtractErrorMessage(errBytes, http.StatusText(resp.StatusCode))
		writeJSONError(w, resp.StatusCode, msg)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	var currentEvent string

	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(trimmed, "event:") {
				currentEvent = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			} else if strings.HasPrefix(trimmed, "data:") && currentEvent == "snapshot" {
				rawData := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				var snap protocol.ObserveSnapshot
				if json.Unmarshal([]byte(rawData), &snap) == nil {
					sess.setCanParticipate(snap.CanParticipate)
				}
			} else if trimmed == "" {
				currentEvent = ""
			}

			if _, writeErr := io.WriteString(w, line); writeErr != nil {
				return
			}
			if trimmed == "" {
				flusher.Flush()
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (s *Server) handleObserveHistory(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}

	var req struct {
		Connection string `json:"connection"`
		Limit      int    `json:"limit"`
		Through    string `json:"through"`
		After      string `json:"after,omitempty"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Connection) == "" {
		writeJSONError(w, http.StatusBadRequest, "connection is required")
		return
	}
	if req.Limit <= 0 || req.Limit > 32 {
		req.Limit = 32
	}

	upstreamReq := protocol.ObserveHistoryRequest{
		Action:     "history",
		Connection: req.Connection,
		Limit:      req.Limit,
		Through:    req.Through,
		After:      req.After,
	}

	status, _, body, err := sess.client.PostJSON(r.Context(), "/v2/observe", upstreamReq)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	forwardUpstreamResponse(w, status, body)
}

func (s *Server) handleParticipation(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	if known, allowed := sess.participationState(); known && !allowed {
		writeJSONError(w, http.StatusUnauthorized, "observation-only connection cannot call /v2/participate")
		return
	}

	var req protocol.ParticipantActionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch req.Action {
	case "whoami", "join":
		// Does not require member_id.
	case "leave", "inbox", "ack", "send", "reply":
		if strings.TrimSpace(req.MemberID) == "" {
			writeJSONError(w, http.StatusBadRequest, "member_id is required for this action")
			return
		}
	default:
		writeJSONError(w, http.StatusBadRequest, "unsupported participation action")
		return
	}

	if req.Action == "send" && strings.TrimSpace(req.ToID) == "" {
		writeJSONError(w, http.StatusBadRequest, "to_id is required for send")
		return
	}
	status, _, body, err := sess.client.PostJSON(r.Context(), "/v2/participate", req)
	if err != nil {
		// Never automatically retry send/reply or any mutating action on transport error.
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	forwardUpstreamResponse(w, status, body)
}

func (s *Server) lookupSession(r *http.Request) *viewerSession {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sessions[cookie.Value]
}

// Compare the tab's original connection with the current browser cookie.
// An empty generation is valid only for creating a brand new session.
func matchesGeneration(sess *viewerSession, r *http.Request) bool {
	expected := r.Header.Get(generationHeader)
	if sess == nil {
		return expected == ""
	}
	return expected == sess.generation
}

func sessionChanged(w http.ResponseWriter) {
	writeJSONError(w, http.StatusConflict, "Connection changed in another tab. Reload to use the current connection.")
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) *viewerSession {
	sess := s.lookupSession(r)
	if !matchesGeneration(sess, r) {
		sessionChanged(w)
		return nil
	}
	if sess == nil {
		writeJSONError(w, http.StatusUnauthorized, "no active connection session")
		return nil
	}
	return sess
}

func forwardUpstreamResponse(w http.ResponseWriter, status int, body []byte) {
	if status >= 400 {
		msg := protocol.ExtractErrorMessage(body, http.StatusText(status))
		writeJSONError(w, status, msg)
		return
	}
	if !json.Valid(body) {
		writeJSONError(w, http.StatusBadGateway, "upstream returned invalid or empty JSON")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func isAllowedLoopbackHostHeader(hostHeader string) bool {
	if strings.TrimSpace(hostHeader) == "" {
		return false
	}
	hostname := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		hostname = h
	} else {
		hostname = strings.Trim(hostHeader, "[]")
	}
	return upstream.IsLoopbackHostname(hostname)
}

func isAllowedSameOriginRequest(r *http.Request) bool {
	if fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); fetchSite != "" {
		if fetchSite != "same-origin" && fetchSite != "none" {
			return false
		}
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https" {
		return false
	}
	if !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	return isAllowedLoopbackHostHeader(u.Host)
}

func setCommonSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func decodeJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, maxRequestBody)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON request body")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, protocol.APIError{Error: msg})
}

func randomToken(numBytes int) string {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
