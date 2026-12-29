package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/the-fabri/consortium-viewer/internal/protocol"
	"github.com/the-fabri/consortium-viewer/internal/updates"
	"github.com/the-fabri/consortium-viewer/internal/upstream"
	"github.com/the-fabri/consortium-viewer/internal/viewer"
	"github.com/the-fabri/consortium-viewer/web"
)

const (
	sessionCookieName = "cstm_viewer_sid"
	generationHeader  = "X-Viewer-Generation"
	maxRequestBody    = 2 << 20 // 2 MiB
)

// Server serves the static web viewer and proxies authenticated v2 API calls
// over loopback without exposing upstream bearer keys or forwarding browser Origins.
type Server struct {
	fileServer http.Handler
	updates    *updates.Checker
	mu         sync.RWMutex
	sessions   map[string]*viewer.Session
	lifetime   context.Context
	cancel     context.CancelFunc
}

// New creates a new local viewer HTTP handler.
func New(staticFS fs.FS, checker *updates.Checker) *Server {
	var fileHandler http.Handler
	if staticFS != nil {
		fileHandler = http.FileServer(http.FS(staticFS))
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return &Server{
		updates:    checker,
		lifetime:   lifetime,
		cancel:     cancel,
		fileServer: fileHandler,
		sessions:   make(map[string]*viewer.Session),
	}
}

// Close cancels all active upstream observation streams.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel()
	clear(s.sessions)
}

// sessionLocked returns an empty session for a new browser. A stale generation
// will fail even if the browser no longer has its original cookie.
func (s *Server) sessionLocked(r *http.Request) (string, *viewer.Session) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if sess := s.sessions[cookie.Value]; sess != nil {
			return cookie.Value, sess
		}
	}
	return "", viewer.New(s.lifetime)
}

func (s *Server) session(r *http.Request) *viewer.Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, sess := s.sessionLocked(r)
	return sess
}

// A page loading for the first time has no generation yet. Hold the cookie
// lookup and its snapshot together so a rotation cannot expose a new session.
func (s *Server) status(r *http.Request) viewer.Reply {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, sess := s.sessionLocked(r)
	return sess.Status(r.Header.Get(generationHeader))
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
	w.Header().Set("Content-Security-Policy", web.ContentSecurityPolicy)
	w.Header().Set("X-Frame-Options", "DENY")
	s.fileServer.ServeHTTP(w, r)
}

func (s *Server) routeAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/updates":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
			writeJSONError(w, http.StatusUnsupportedMediaType, "JSON required")
			return
		}
		var req updates.Request
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		report, err := s.updates.Check(r.Context(), req)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, report)
	case "/api/session":
		switch r.Method {
		case http.MethodGet:
			writeReply(w, s.status(r))
		case http.MethodPost:
			s.changeSession(w, r, true)
		case http.MethodDelete:
			s.changeSession(w, r, false)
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
		handleAction(w, r, s.session(r).History)
	case "/api/participate":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		handleAction(w, r, s.session(r).Participate)
	default:
		writeJSONError(w, http.StatusNotFound, "unknown API route")
	}
}

// Rotate the HttpOnly cookie atomically with a successful connection change.
func (s *Server) changeSession(w http.ResponseWriter, r *http.Request, connect bool) {
	var req viewer.Credentials
	if connect {
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	generation := r.Header.Get(generationHeader)
	s.mu.Lock()
	id, sess := s.sessionLocked(r)
	var reply viewer.Reply
	if connect {
		reply = sess.Connect(generation, req)
	} else {
		reply = sess.Disconnect(generation)
	}
	if reply.Status == http.StatusOK {
		delete(s.sessions, id)
		cookie := &http.Cookie{Name: sessionCookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode}
		if connect {
			cookie.Value = randomToken(32)
			s.sessions[cookie.Value] = sess
		} else {
			cookie.MaxAge = -1
		}
		http.SetCookie(w, cookie)
	}
	s.mu.Unlock()
	writeReply(w, reply)
}

func handleAction[T any](w http.ResponseWriter, r *http.Request, action func(context.Context, string, T) viewer.Reply) {
	var req T
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeReply(w, action(r.Context(), r.Header.Get(generationHeader), req))
}

func writeReply(w http.ResponseWriter, reply viewer.Reply) {
	writeJSON(w, reply.Status, reply.Body)
}

func (s *Server) handleObserveStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	viewer.Observe(r.Context(), s.session(r), r.Header.Get(generationHeader), func(reply viewer.Reply) error {
		if reply.Status != http.StatusOK {
			writeReply(w, reply)
			return nil
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		return nil
	}, func(frame []byte) error {
		_, err := w.Write(frame)
		flusher.Flush()
		return err
	})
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
