package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponseSizeAccountsForJSONEscaping(t *testing.T) {
	for _, size := range []int{(32 * 65536 * 6) + 65536, maxJSONBodyBytes + 1} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`"` + strings.Repeat("a", size-2) + `"`))
		}))
		client, err := NewClient(server.URL, "test-key")
		if err != nil {
			t.Fatal(err)
		}
		_, _, body, err := client.PostJSON(context.Background(), "/v2/observe", map[string]string{"action": "history"})
		server.Close()
		if size <= maxJSONBodyBytes {
			if err != nil || len(body) != size {
				t.Fatalf("history length=%d err=%v", len(body), err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "exceeds") || len(body) != 0 {
			t.Fatalf("oversized history length=%d err=%v", len(body), err)
		}
	}
}

func TestValidateHostURL(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"http://127.0.0.1:7477", "http://127.0.0.1:7477"},
		{"http://127.0.0.1:7477/", "http://127.0.0.1:7477"},
		{"http://localhost:7477", "http://localhost:7477"},
		{"http://[::1]:7477", "http://[::1]:7477"},
		{"https://consortium.example.com", "https://consortium.example.com"},
		{"https://consortium.example.com:8443/prefix/", "https://consortium.example.com:8443/prefix"},
	}
	for _, tc := range valid {
		got, err := ValidateHostURL(tc.in)
		if err != nil {
			t.Errorf("ValidateHostURL(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ValidateHostURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"http://example.com:7477",       // plain HTTP to remote host must be rejected
		"http://192.168.1.50:7477",      // plain HTTP to LAN IP must be rejected
		"ftp://127.0.0.1:7477",          // non-HTTP scheme
		"javascript:alert(1)",           // dangerous scheme
		"https://user:pass@example.com", // embedded credentials
		"http://127.0.0.1:7477?key=1",   // query string forbidden
		"http://127.0.0.1:7477#frag",    // fragment forbidden
	}
	for _, in := range invalid {
		if _, err := ValidateHostURL(in); err == nil {
			t.Errorf("ValidateHostURL(%q) expected error, got nil", in)
		}
	}
}

func TestClientBlocksRedirectsAndOmitsOrigin(t *testing.T) {
	var seenOrigin string
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenOrigin = r.Header.Get("Origin")
		http.Redirect(w, r, "https://other.example/steal", http.StatusTemporaryRedirect)
	}))
	defer redirectSrv.Close()

	client, err := NewClient(redirectSrv.URL, "secret-test-key")
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	_, _, _, err = client.PostJSON(context.Background(), "/v2/observe", map[string]string{"action": "history"})
	if !errors.Is(err, ErrRedirectBlocked) {
		t.Fatalf("expected ErrRedirectBlocked on PostJSON, got: %v", err)
	}
	if seenOrigin != "" {
		t.Fatalf("expected no Origin header sent to upstream, got %q", seenOrigin)
	}

	resp, err := client.OpenObserveStream(context.Background())
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrRedirectBlocked) {
		t.Fatalf("expected ErrRedirectBlocked on OpenObserveStream, got: %v", err)
	}
}
