package updates

import (
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type transport func(*http.Request) *http.Response

func (fn transport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req), nil }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func isolated(t *testing.T) {
	t.Helper()
	for _, env := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "AppData", "LocalAppData"} {
		t.Setenv(env, t.TempDir())
	}
}

func check(t *testing.T, c *Checker, action string) Report {
	t.Helper()
	r, err := c.Check(t.Context(), Request{Action: action})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAutomaticChecksOnlyReadFixedFeedsAndShareCache(t *testing.T) {
	isolated(t)
	var calls atomic.Int32
	fake := transport(func(req *http.Request) *http.Response {
		calls.Add(1)
		if req.Method != "GET" || req.Body != nil || req.UserAgent() != "Consortium-Viewer" ||
			req.Header.Get("Accept") != "application/vnd.github+json" || len(req.Header) != 2 {
			t.Error("unexpected request metadata")
		}
		switch req.URL.String() {
		case viewerFeed:
			return response(200, `[
				{"tag_name":"v0.9.9"}, {"tag_name":"v0.10.0","prerelease":true},
				{"tag_name":"v1.0.0","draft":true}, {"tag_name":"v1.1.0-rc.1"},
				{"tag_name":"v1.01.1"}, {"tag_name":"v2.0.0/other"}, {"tag_name":"v0.7.0"}
			]`)
		case hostFeed:
			return response(200, `[{"tag_name":"v2.1.3"},{"tag_name":"v2.1.12"}]`)
		default:
			t.Error("unexpected destination")
			return response(404, "")
		}
	})
	c := New("v0.8.0", false)
	c.client.Transport = fake
	if r := check(t, c, "status"); !r.Automatic || r.Version != "v0.8.0" || calls.Load() != 0 {
		t.Fatal("status must be local")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			r, err := c.Check(t.Context(), Request{Action: "auto"})
			if err != nil || r.Releases.Viewer.Tag != "v0.10.0" || r.Releases.Host.Tag != "v2.1.12" {
				t.Errorf("wrong release selection: %+v, %v", r, err)
			}
		})
	}
	wg.Wait()
	reopened := New("v0.9.0", false)
	reopened.client.Transport = fake
	if r := check(t, reopened, "auto"); r.Releases != c.releases || calls.Load() != 2 {
		t.Fatal("successful checks should be cached across windows and launches")
	}
	reopened.releases.Host.CheckedAt = time.Now().Add(-lifetime).Unix()
	if check(t, reopened, "status").Releases.Host.Tag != "" {
		t.Fatal("expired host tag still visible")
	}
	check(t, reopened, "auto")
	if calls.Load() != 3 {
		t.Fatal("only the expired feed should refresh")
	}
	check(t, reopened, "manual")
	if calls.Load() != 5 {
		t.Fatal("manual refresh must bypass cache")
	}
	if b, err := os.ReadFile(c.cache); err != nil || strings.Contains(string(b), "v0.9.0") {
		t.Fatal("cache should contain public release data only")
	}
}

func TestOptOutSurvivesRestartAndLaunchSwitchBlocksManualChecks(t *testing.T) {
	isolated(t)
	var calls atomic.Int32
	fake := transport(func(req *http.Request) *http.Response {
		calls.Add(1)
		return response(200, `[{"tag_name":"v1.0.0"}]`)
	})
	c := New("devel", false)
	c.client.Transport = fake
	no := false
	r, err := c.Check(t.Context(), Request{Action: "configure", Automatic: &no})
	if err != nil || r.Automatic {
		t.Fatalf("could not opt out: %v", err)
	}
	c = New("devel", false)
	c.client.Transport = fake
	if check(t, c, "auto").Automatic || calls.Load() != 0 {
		t.Fatal("opt-out did not persist")
	}
	if err := os.WriteFile(c.preferences, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := check(t, c, "auto"); !r.SettingsError || r.Automatic || calls.Load() != 0 {
		t.Fatal("corrupt preferences should disable automatic network requests")
	}
	check(t, c, "manual")
	if calls.Load() != 2 {
		t.Fatal("explicit manual refresh should still work")
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{c.preferences, c.cache} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0077 != 0 {
				t.Fatal("update data should be private")
			}
		}
	}
	blocked := New("v1.0.0", true)
	blocked.client.Transport = fake
	for _, action := range []string{"status", "auto", "manual"} {
		r := check(t, blocked, action)
		if !r.Disabled || r.Automatic || r.Version != "v1.0.0" || calls.Load() != 2 {
			t.Fatal("launch restriction was not enforced")
		}
	}
}

func TestFailedFeedDoesNotRedirectOrMaskOtherProduct(t *testing.T) {
	isolated(t)
	c := New("devel", false)
	c.client.Transport = transport(func(req *http.Request) *http.Response {
		switch req.URL.String() {
		case viewerFeed:
			return response(200, `[{"tag_name":"v0.1.1"}]`)
		case hostFeed:
			redirect := response(http.StatusFound, "")
			redirect.Header.Set("Location", "https://other.example/releases")
			return redirect
		default:
			t.Error("followed a redirect")
			return response(500, "")
		}
	})
	r := check(t, c, "auto")
	if r.Releases.Host != (Release{}) || r.Releases.Viewer.Tag != "v0.1.1" {
		t.Fatal("feed failures must remain independent")
	}
}
