// Package updates checks fixed public GitHub release feeds. The checker has no
// access to viewer sessions, host addresses, credentials or observed versions.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	viewerFeed = "https://api.github.com/repos/the-fabri/consortium-viewer/releases?per_page=100"
	hostFeed   = "https://api.github.com/repos/the-fabri/consortium/releases?per_page=100"
	lifetime   = 24 * time.Hour
)

type Request struct {
	Action    string `json:"action"`
	Automatic *bool  `json:"automatic,omitempty"`
}

type Release struct {
	Tag       string `json:"tag,omitempty"`
	CheckedAt int64  `json:"checked_at,omitempty"`
}

func (r Release) fresh(now time.Time) bool {
	age := now.Sub(time.Unix(r.CheckedAt, 0))
	return releaseTag.MatchString(r.Tag) && age >= 0 && age < lifetime
}

type catalog struct {
	Viewer Release `json:"viewer"`
	Host   Release `json:"host"`
}

type Report struct {
	Version       string  `json:"version"`
	Automatic     bool    `json:"automatic"`
	Disabled      bool    `json:"disabled"`
	SettingsError bool    `json:"settings_error,omitempty"`
	Releases      catalog `json:"releases"`
}

// One checker per process, shared by browser tabs. Its lock is independent of
// session and stream locks, so an offline check cannot delay a connection.
type Checker struct {
	mu          sync.Mutex
	version     string
	disabled    bool
	preferences string
	cache       string
	releases    catalog
	client      *http.Client
}

func New(version string, disabled bool) *Checker {
	c := &Checker{
		version: version, disabled: disabled,
		client: &http.Client{
			Timeout:       8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if disabled {
		return c
	}
	if dir, err := os.UserConfigDir(); err == nil {
		c.preferences = filepath.Join(dir, "consortium-viewer", "updates.json")
	}
	if dir, err := os.UserCacheDir(); err == nil {
		c.cache = filepath.Join(dir, "consortium-viewer", "releases.json")
		var saved catalog
		if readJSON(c.cache, &saved) == nil {
			c.releases = saved
		}
	}
	return c
}

type preferences struct {
	Automatic bool `json:"automatic"`
}

// Check is the entire update API exposed to both the Wails and loopback UI.
// Only an explicit manual check may bypass the preference or the daily cache.
func (c *Checker) Check(ctx context.Context, req Request) (Report, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := Report{Version: c.version, Disabled: c.disabled}
	if c.disabled {
		return result, nil
	}
	var prefs preferences
	err := readJSON(c.preferences, &prefs)
	switch {
	case errors.Is(err, os.ErrNotExist) && c.preferences != "":
		result.Automatic = true
	case err != nil:
		// An unreadable opt-out must not silently enable network requests.
		result.SettingsError = true
	default:
		result.Automatic = prefs.Automatic
	}
	switch req.Action {
	case "status":
	case "configure":
		if req.Automatic == nil {
			return Report{}, errors.New("missing update preference")
		}
		if err := writeJSON(c.preferences, preferences{Automatic: *req.Automatic}); err != nil {
			return Report{}, errors.New("could not save update preference")
		}
		result.Automatic = *req.Automatic
		result.SettingsError = false
	case "auto", "manual":
		if req.Action == "manual" || result.Automatic {
			c.refresh(ctx, req.Action == "manual")
		}
	default:
		return Report{}, errors.New("unknown update action")
	}
	// Do not present an expired, malformed or future-dated cache as current,
	// even when automatic checks are off.
	now := time.Now()
	if c.releases.Viewer.fresh(now) {
		result.Releases.Viewer = c.releases.Viewer
	}
	if c.releases.Host.fresh(now) {
		result.Releases.Host = c.releases.Host
	}
	return result, nil
}

func (c *Checker) refresh(ctx context.Context, force bool) {
	now := time.Now()
	var wg sync.WaitGroup
	before := c.releases
	check := func(feed string, release *Release) {
		if !force && release.fresh(now) {
			return
		}
		wg.Go(func() {
			tag, err := c.latest(ctx, feed)
			if err != nil {
				*release = Release{}
				return
			}
			*release = Release{Tag: tag, CheckedAt: now.Unix()}
		})
	}
	check(viewerFeed, &c.releases.Viewer)
	check(hostFeed, &c.releases.Host)
	wg.Wait()
	if before != c.releases {
		// A missing cache must not prevent a successful in-memory check.
		_ = writeJSON(c.cache, c.releases)
	}
}

// Early Access is a GitHub flag on ordinary vX.Y.Z tags in both projects.
// The /latest endpoint excludes them. Ignore drafts and non-release tags.
var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func (c *Checker) latest(ctx context.Context, feed string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feed, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Consortium-Viewer")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("release feed unavailable")
	}
	const maxFeed = 8 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFeed+1))
	if err != nil || len(b) > maxFeed {
		return "", errors.New("could not read release feed")
	}
	var releases []struct {
		Tag   string `json:"tag_name"`
		Draft bool   `json:"draft"`
	}
	if err := json.Unmarshal(b, &releases); err != nil {
		return "", err
	}
	var best [3]int
	tag := ""
	for _, r := range releases {
		parts := releaseTag.FindStringSubmatch(r.Tag)
		if r.Draft || parts == nil {
			continue
		}
		var v [3]int
		for i := range v {
			v[i], _ = strconv.Atoi(parts[i+1])
		}
		if tag == "" || slices.Compare(v[:], best[:]) > 0 {
			best, tag = v, r.Tag
		}
	}
	if tag == "" {
		return "", errors.New("no published release")
	}
	return tag, nil
}

func readJSON(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return err
	}
	if len(b) > 4096 {
		return errors.New("invalid update settings")
	}
	return json.Unmarshal(b, dst)
}

func writeJSON(path string, data any) error {
	if path == "" {
		return errors.New("no settings directory")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".updates-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(data)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
