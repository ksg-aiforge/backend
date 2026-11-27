// Package meilisearch manages the searchable projection of the product catalog.
package meilisearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

type Config struct {
	URL             string `yaml:"url"`
	Index           string `yaml:"index"`
	Embedder        string `yaml:"embedder"`
	SearchKeyFile   string `yaml:"searchKeyFile"`
	IndexKeyFile    string `yaml:"indexKeyFile"`
	EmbedderKeyFile string `yaml:"embedderKeyFile"`
	Limit           int    `yaml:"limit"`
	ExpandBelow     int    `yaml:"expandBelow"`
	TemplateBytes   int    `yaml:"templateBytes"`
}
type Storage struct {
	embeddingEndpoint string
	client            *http.Client
	cfg               Config
	base              string
	key               string
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func New(c Config, key string) (*Storage, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		u.RawQuery != "" ||
		u.Fragment != "" {

		return nil, errors.New("invalid Meilisearch URL")
	}
	if !identifier.MatchString(c.Index) || !identifier.MatchString(c.Embedder) || key == "" {
		return nil, errors.New("search index, embedder and access key required")
	}
	c = c.withDefaults()
	if c.Limit < 1 || c.Limit > 100 || c.ExpandBelow < 1 || c.ExpandBelow > c.Limit || c.TemplateBytes < 1 ||
		c.TemplateBytes > 8192 {

		return nil, errors.New("invalid search limits")
	}
	return &Storage{embeddingEndpoint: "https://openrouter.ai/api/v1/embeddings",
		client: &http.Client{
			Timeout:       45 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
		cfg:  c,
		key:  key,
		base: strings.TrimRight(c.URL, "/"),
	}, nil
}
func ReadKey(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("reading configured key file")
	}
	k := strings.TrimSpace(string(b))
	if k == "" {
		return "", errors.New("empty configured key")
	}
	return k, nil
}

type httpError struct {
	status int
	code   string
}

func (e httpError) Error() string {
	return fmt.Sprintf("Meilisearch returned HTTP %d (%s)", e.status, e.code)
}
func (s *Storage) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	// The origin is deployment configuration. Paths use validated index names or numeric task IDs.
	//nolint:gosec // G704: only the configured search service receives these requests.
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	req.Header.Set("Content-Type", "application/json")
	//nolint:gosec // G704: redirects are disabled on this fixed-origin client.
	res, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("requesting search service: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		var problem struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 32<<10)).Decode(&problem)
		return httpError{res.StatusCode, problem.Code}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}
func (s *Storage) indexPath() string { return "/indexes/" + s.cfg.Index }
func (s *Storage) task(ctx context.Context, method, path string, in any) error {
	var submitted struct {
		UID *int64 `json:"taskUid"`
	}
	if err := s.call(ctx, method, path, in, &submitted); err != nil {
		return err
	}
	if submitted.UID == nil {
		return errors.New("missing indexing task identifier")
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		var t struct {
			Status string
			Error  struct {
				Code string `json:"code"`
			}
		}
		if err := s.call(ctx, "GET", fmt.Sprintf("/tasks/%d", *submitted.UID), nil, &t); err != nil {
			return err
		}
		switch t.Status {
		case "succeeded":
			return nil
		case "enqueued", "processing":
		default:
			return fmt.Errorf("indexing task %d: %s (%s)", *submitted.UID, t.Status, t.Error.Code)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (c Config) SearchVersion() string {
	c = c.withDefaults()
	s := Storage{cfg: c}
	return fmt.Sprintf("%s/%d/%d/hybrid-0.5", s.Identity(), s.cfg.Limit, s.cfg.ExpandBelow)
}

func (c Config) withDefaults() Config {
	if c.Limit == 0 {
		c.Limit = 20
	}
	if c.ExpandBelow == 0 {
		c.ExpandBelow = 5
	}
	if c.TemplateBytes == 0 {
		c.TemplateBytes = 2048
	}
	return c
}
