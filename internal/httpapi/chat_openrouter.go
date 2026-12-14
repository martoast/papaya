package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/providers"
)

// OpenRouter (Alex, 2026-12-14): an OpenRouter key is a Claude account whose
// chats run Claude Code against openrouter.ai and its open models (GLM,
// DeepSeek, Kimi, Qwen, MiniMax). Its models are OpenRouter's catalogue,
// read in the background and kept for an hour; a chat's model is the
// catalogue's id ("z-ai/glm-5.3").

// openRouterModelsURL is OpenRouter's public model list (no key needed).
var openRouterModelsURL = "https://openrouter.ai/api/v1/models"

// openRouterFamilies are the model makers offered, in the picker's order.
var openRouterFamilies = []string{"z-ai/", "deepseek/", "moonshotai/", "qwen/", "minimax/"}

const (
	openRouterTTL       = time.Hour
	openRouterMaxModels = 60
)

// openRouterCatalog keeps OpenRouter's models.
type openRouterCatalog struct {
	mu      sync.Mutex
	models  []providers.Model
	at      time.Time
	loading bool
}

// Models returns the models read last (nil before the first read), and
// starts a read in the background when there is none or it is older than an
// hour; done is called when a read changed the list.
func (c *openRouterCatalog) Models(done func()) []providers.Model {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loading && time.Since(c.at) > openRouterTTL {
		c.loading = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ms, err := fetchOpenRouterModels(ctx, http.DefaultClient, openRouterModelsURL)
			c.mu.Lock()
			c.loading = false
			changed := err == nil && len(ms) > 0
			if changed {
				c.models, c.at = ms, time.Now()
			} else {
				c.at = time.Now().Add(-openRouterTTL + time.Minute) // try again in a minute
			}
			c.mu.Unlock()
			if changed && done != nil {
				done()
			}
		}()
	}
	return slices.Clone(c.models)
}

// fetchOpenRouterModels reads the catalogue: the models of the families that
// take tools (Claude Code needs them), one entry per id; aliases ("~…"),
// batch and TEE variants left out; free variants kept and named so.
func fetchOpenRouterModels(ctx context.Context, hc *http.Client, url string) ([]providers.Model, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &httpStatusError{res.StatusCode}
	}
	var body struct {
		Data []struct {
			ID        string   `json:"id"`
			Name      string   `json:"name"`
			Supported []string `json:"supported_parameters"`
			Created   int64    `json:"created"`
		} `json:"data"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 8<<20)).Decode(&body); err != nil {
		return nil, err
	}
	type entry struct {
		m       providers.Model
		family  int
		created int64
	}
	var es []entry
	for _, d := range body.Data {
		fam := slices.IndexFunc(openRouterFamilies, func(p string) bool { return strings.HasPrefix(d.ID, p) })
		if fam < 0 || !slices.Contains(d.Supported, "tools") || strings.HasPrefix(d.ID, "~") ||
			strings.HasSuffix(d.ID, ":batch") || strings.HasSuffix(d.ID, ":tee") || strings.ContainsAny(d.ID, " \\\"") {
			continue
		}
		label := strings.TrimSpace(d.Name)
		if label == "" {
			label = d.ID
		}
		if strings.HasSuffix(d.ID, ":free") && !strings.Contains(strings.ToLower(label), "free") {
			label += " (free)"
		}
		es = append(es, entry{providers.Model{ID: d.ID, Label: label}, fam, d.Created})
	}
	slices.SortStableFunc(es, func(a, b entry) int {
		if a.family != b.family {
			return a.family - b.family
		}
		return int(b.created - a.created) // newest first within a maker
	})
	out := make([]providers.Model, 0, min(len(es), openRouterMaxModels))
	for _, e := range es {
		if len(out) == openRouterMaxModels {
			break
		}
		out = append(out, e.m)
	}
	// The default is a free model (the newest maker first): a key with no
	// credit still works; else the first.
	def := slices.IndexFunc(out, func(m providers.Model) bool { return strings.HasSuffix(m.ID, ":free") })
	if def < 0 && len(out) > 0 {
		def = 0
	}
	if def >= 0 {
		out[def].IsDefault = true
	}
	return out, nil
}

type httpStatusError struct{ code int }

func (e *httpStatusError) Error() string { return "openrouter: " + http.StatusText(e.code) }
