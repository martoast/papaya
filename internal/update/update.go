// Package update tells the hub's admin when a newer Papaya release is out.
//
// The checker asks GitHub for the latest release of the Papaya repository
// now and then (Every, default twelve hours; the first look a minute after
// start). Nothing is downloaded or run: the page shows the installer command,
// which upgrades a Docker or native install in place and rolls back if the
// new version does not come up (site/install.sh). A Docker container cannot
// replace itself, so the update is always run on the machine, never by the
// hub.
//
// Builds that are not releases (a version with a pre-release part, such as
// 0.4.0-chat-pilot.<sha>, or the unstamped 0.1.0) never show the notice:
// they are ahead of or beside the releases, not behind them.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LatestURL is GitHub's latest-release answer for the Papaya repository.
const LatestURL = "https://api.github.com/repos/martoast/papaya/releases/latest"

// Command upgrades Papaya where it runs (Docker or a service).
const Command = "curl -fsSL https://papaya.fullstacklabs.org/install.sh | sh"

// Status is what the page is told.
type Status struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	Available bool   `json:"available"`
	URL       string `json:"url,omitempty"`     // the release's page (its notes)
	Command   string `json:"command,omitempty"` // only when Available
	CheckedAt int64  `json:"checkedAt,omitempty"`
}

// Checker looks for a newer release.
type Checker struct {
	Current string
	URL     string        // default LatestURL
	Client  *http.Client  // default: 15 s timeout
	Every   time.Duration // default 12 h
	First   time.Duration // default 1 min

	mu     sync.Mutex
	latest string
	page   string
	at     int64
}

// Start checks in the background until ctx ends.
func (c *Checker) Start(ctx context.Context) {
	first, every := c.First, c.Every
	if first <= 0 {
		first = time.Minute
	}
	if every <= 0 {
		every = 12 * time.Hour
	}
	go func() {
		t := time.NewTimer(first)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			_ = c.Check(ctx) // a failed look keeps the last answer; the next one tries again
			t.Reset(every)
		}
	}()
}

// Check asks for the latest release once.
func (c *Checker) Check(ctx context.Context) error {
	url, client := c.URL, c.Client
	if url == "" {
		url = LatestURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "papaya-update-check")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("update check: %s", res.Status)
	}
	var rel struct {
		Tag        string `json:"tag_name"`
		Page       string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20)).Decode(&rel); err != nil {
		return fmt.Errorf("update check: %w", err)
	}
	if rel.Draft || rel.Prerelease {
		return nil
	}
	v := strings.TrimPrefix(strings.TrimSpace(rel.Tag), "v")
	if _, ok := parse(v); !ok {
		return fmt.Errorf("update check: unreadable tag %q", rel.Tag)
	}
	c.mu.Lock()
	c.latest, c.page, c.at = v, rel.Page, time.Now().UnixMilli()
	c.mu.Unlock()
	return nil
}

// Status is the latest answer.
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Status{Current: c.Current, Latest: c.latest, URL: c.page, CheckedAt: c.at}
	if Newer(c.latest, c.Current) {
		s.Available, s.Command = true, Command
	}
	return s
}

// Newer reports whether release latest is newer than the running version
// current. A current that is not a plain release (a pre-release part, or
// the unstamped 0.1.0) is never behind.
func Newer(latest, current string) bool {
	l, ok := parse(latest)
	if !ok {
		return false
	}
	cur := strings.TrimPrefix(strings.TrimSpace(current), "v")
	if cur == "" || cur == "0.1.0" || strings.ContainsAny(cur, "-+") {
		return false
	}
	c, ok := parse(cur)
	if !ok {
		return false
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

// parse reads MAJOR.MINOR.PATCH; anything else (a pre-release part too) is
// not a release.
func parse(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
