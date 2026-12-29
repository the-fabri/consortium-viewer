package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/the-fabri/consortium-viewer/internal/server"
	"github.com/the-fabri/consortium-viewer/internal/updates"
	"github.com/the-fabri/consortium-viewer/web"
)

type tabSession struct {
	cookie     *http.Cookie
	generation string
}

func newTab(t *testing.T, resp *http.Response, body []byte) *tabSession {
	t.Helper()
	var info struct {
		Generation string `json:"generation"`
	}
	if err := json.Unmarshal(body, &info); err != nil || info.Generation == "" {
		t.Fatalf("missing connection generation: %v", err)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || bytes.Contains(body, []byte(cookies[0].Value)) {
		t.Fatal("expected private HttpOnly cookie")
	}
	return &tabSession{cookie: cookies[0], generation: info.Generation}
}

func (tab *tabSession) attach(r *http.Request) {
	if tab != nil {
		if tab.cookie != nil {
			r.AddCookie(tab.cookie)
		}
		if tab.generation != "" {
			r.Header.Set("X-Viewer-Generation", tab.generation)
		}
	}
}

func doJSON(t *testing.T, client *http.Client, method, url string, tab *tabSession, body any) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	tab.attach(req)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, data
}

func TestUpdatesAreLocalWithoutASession(t *testing.T) {
	s := server.New(web.StaticFS(), updates.New("v1.2.3", true))
	defer s.Close()
	for _, tc := range []struct {
		method, origin, media string
		want                  int
	}{
		{"POST", "http://127.0.0.1:7480", "application/json", 200},
		{"POST", "https://other.example", "application/json", 403},
		{"POST", "", "text/plain", 415},
		{"GET", "", "application/json", 405},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:7480/api/updates", strings.NewReader(`{"action":"manual"}`))
		req.Header.Set("Content-Type", tc.media)
		req.Header.Set("Origin", tc.origin)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != tc.want || rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected update response for %+v: %d", tc, rec.Code)
		}
		if rec.Code == 200 {
			var report updates.Report
			if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil || report.Version != "v1.2.3" || !report.Disabled {
				t.Fatal("missing version or disabled flag")
			}
		}
	}
}

func TestSecurityHostAndOriginGuards(t *testing.T) {
	viewerSrv := server.New(web.StaticFS(), updates.New("devel", true))
	defer viewerSrv.Close()

	// 1. Non-loopback Host header (DNS rebinding) must be rejected with 403.
	req := httptest.NewRequest(http.MethodGet, "http://evil.example/api/session", nil)
	req.Host = "evil.example:7480"
	rec := httptest.NewRecorder()
	viewerSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host, got %d", rec.Code)
	}

	// 2. Cross-origin Origin header must be rejected with 403.
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7480/api/session", strings.NewReader(`{}`))
	req2.Host = "127.0.0.1:7480"
	req2.Header.Set("Origin", "https://attacker.example")
	rec2 := httptest.NewRecorder()
	viewerSrv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Origin, got %d", rec2.Code)
	}

	// 3. Cross-site Sec-Fetch-Site must be rejected with 403.
	req3 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7480/api/session", nil)
	req3.Host = "127.0.0.1:7480"
	req3.Header.Set("Sec-Fetch-Site", "cross-site")
	rec3 := httptest.NewRecorder()
	viewerSrv.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site, got %d", rec3.Code)
	}

	// 4. Same-origin loopback request succeeds and serves static UI with CSP.
	req4 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7480/", nil)
	req4.Host = "127.0.0.1:7480"
	rec4 := httptest.NewRecorder()
	viewerSrv.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected 200 for index.html, got %d", rec4.Code)
	}
	if csp := rec4.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("expected strict CSP header, got %q", csp)
	}
}

func TestStaleTabCannotActOnReplacedConnection(t *testing.T) {
	// These requests must finish locally before any upstream I/O.
	backend := server.New(web.StaticFS(), updates.New("devel", true))
	viewer := httptest.NewServer(backend)
	defer viewer.Close()
	defer backend.Close()
	const host = "http://127.0.0.1:0"
	const key = "test-only"
	client := viewer.Client()
	client.Timeout = 5 * time.Second
	start := func(tab *tabSession) *tabSession {
		resp, body := doJSON(t, client, http.MethodPost, viewer.URL+"/api/session", tab, map[string]string{"host": host, "key": key})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("connect failed: %s", body)
		}
		if bytes.Contains(body, []byte(key)) {
			t.Fatal("connection key echoed in session response")
		}
		return newTab(t, resp, body)
	}
	a := start(nil)
	b := start(a)
	// Both tabs now send B's cookie. A still has its own generation and UI.
	stale := &tabSession{cookie: b.cookie, generation: a.generation}
	for _, tc := range []struct {
		method, path string
		data         any
	}{
		{http.MethodGet, "/api/session", nil},
		{http.MethodGet, "/api/observe/stream", nil},
		{http.MethodPost, "/api/observe/history", map[string]string{"connection": "stale"}},
		{http.MethodPost, "/api/participate", map[string]string{"action": "join", "alias": "other"}},
		{http.MethodPost, "/api/participate", map[string]string{"action": "whoami"}},
		{http.MethodDelete, "/api/session", nil},
		{http.MethodPost, "/api/session", map[string]string{"host": host, "key": key}},
	} {
		resp, _ := doJSON(t, client, tc.method, viewer.URL+tc.path, stale, tc.data)
		if resp.StatusCode != http.StatusConflict || len(resp.Cookies()) != 0 {
			t.Fatalf("stale %s %s: %d", tc.method, tc.path, resp.StatusCode)
		}
	}
	for _, bad := range []*tabSession{{cookie: b.cookie}, {generation: b.generation}, a} {
		resp, _ := doJSON(t, client, http.MethodPost, viewer.URL+"/api/participate", bad, map[string]string{"action": "whoami"})
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("invalid binding accepted: %d", resp.StatusCode)
		}
	}
	resp, body := doJSON(t, client, http.MethodGet, viewer.URL+"/api/session", &tabSession{cookie: b.cookie}, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(b.generation)) || bytes.Contains(body, []byte(b.cookie.Value)) {
		t.Fatal("could not resume the current tab independently of its cookie secret")
	}
	resp, _ = doJSON(t, client, http.MethodDelete, viewer.URL+"/api/session", b, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatal("could not disconnect B")
	}
}
