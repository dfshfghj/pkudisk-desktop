// Package disk implements the northbound AnyShare APIs used by PKU Disk.
package disk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Origin      = "https://disk.pku.edu.cn"
	efast       = "/api/efast/v1/"
	maxMetadata = 32 << 20
)

// Client is safe to reuse for concurrent operations.
type Client struct {
	origin      *url.URL
	tokenMu     sync.Mutex
	token       string
	refresh     func(context.Context) (string, error)
	apiHTTP     *http.Client
	storageHTTP *http.Client
}

func New(accessToken string) *Client {
	origin, _ := url.Parse(Origin)
	return newClient(origin, accessToken)
}

// NewWithRefresh uses refresh when the API explicitly rejects an expired session.
func NewWithRefresh(accessToken string, refresh func(context.Context) (string, error)) *Client {
	client := New(accessToken)
	client.refresh = refresh
	return client
}

func newClient(origin *url.URL, token string) *Client {
	return &Client{
		origin: origin, token: token,
		apiHTTP: &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		storageHTTP: &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

type APIError struct {
	Operation    string
	Status       int
	Code         string
	invalidGrant bool
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: HTTP %d, AnyShare %s", e.Operation, e.Status, e.Code)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Operation, e.Status)
}

func (e *APIError) SessionExpired() bool {
	return e.invalidGrant || e.Code == "401001001" || (e.Status == http.StatusUnauthorized && (e.Code == "" || e.Code == "401"))
}

func responseError(operation string, status int, data []byte) error {
	var envelope struct {
		Code    json.RawMessage `json:"code"`
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		code := strings.Trim(string(envelope.Code), `"`)
		if status == http.StatusBadRequest && (string(envelope.Error) == `"invalid_grant"` || bytes.Contains(envelope.Message, []byte("invalid_grant"))) {
			return &APIError{Operation: operation, Status: status, Code: code, invalidGrant: true}
		}
		if n, err := strconv.ParseInt(code, 10, 64); err == nil && n != 0 && n != 200 {
			return &APIError{Operation: operation, Status: status, Code: code}
		}
	}
	if status < 200 || status >= 300 {
		return &APIError{Operation: operation, Status: status}
	}
	return nil
}

func readLimited(body io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errors.New("response exceeds size limit")
	}
	return data, err
}

func (c *Client) call(ctx context.Context, method, endpoint string, input any) ([]byte, string, error) {
	c.tokenMu.Lock()
	token := c.token
	c.tokenMu.Unlock()
	data, contentType, err := c.callWithToken(ctx, method, endpoint, input, token)
	var apiErr *APIError
	if c.refresh == nil || !errors.As(err, &apiErr) || !apiErr.SessionExpired() {
		return data, contentType, err
	}
	newToken, err := c.renew(ctx, token)
	if err != nil {
		return nil, "", err
	}
	return c.callWithToken(ctx, method, endpoint, input, newToken)
}

func (c *Client) renew(ctx context.Context, stale string) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.token != stale {
		return c.token, nil
	}
	token, err := c.refresh(ctx)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", errors.New("session refresh returned no access token")
	}
	c.token = token
	return token, nil
}

func (c *Client) callWithToken(ctx context.Context, method, endpoint string, input any, token string) ([]byte, string, error) {
	if token == "" {
		return nil, "", errors.New("missing access token")
	}
	var payload io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, "", err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin.String()+endpoint, payload)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Language", "zh-CN")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.apiHTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	data, err := readLimited(res.Body, maxMetadata)
	if err != nil {
		return nil, "", err
	}
	if err := responseError(strings.SplitN(endpoint, "?", 2)[0], res.StatusCode, data); err != nil {
		return nil, "", err
	}
	return data, res.Header.Get("Content-Type"), nil
}

func (c *Client) json(ctx context.Context, method, endpoint string, input, output any) error {
	data, _, err := c.call(ctx, method, endpoint, input)
	if err != nil {
		return err
	}
	if output == nil {
		if len(bytes.TrimSpace(data)) != 0 && (bytes.TrimSpace(data)[0] != '{' || !json.Valid(data)) {
			return fmt.Errorf("%s: expected a JSON object or no content", endpoint)
		}
		return nil
	}
	if err := json.Unmarshal(data, output); err != nil {
		return fmt.Errorf("%s: invalid JSON response: %w", endpoint, err)
	}
	return nil
}

type User struct {
	ID   string `json:"userid"`
	Name string `json:"name"`
}

func (c *Client) WhoAmI(ctx context.Context) (User, error) {
	var user User
	const endpoint = "/api/eacp/v1/user/get"
	err := c.json(ctx, http.MethodGet, endpoint, nil, &user)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "" &&
		(apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusMethodNotAllowed) {
		err = c.json(ctx, http.MethodPost, endpoint, map[string]any{}, &user)
	}
	if err == nil && user.ID == "" {
		err = errors.New("user/get did not return a user ID")
	}
	return user, err
}

type Entry struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Revision   string `json:"rev"`
	Size       int64  `json:"size"`
	IsDir      bool   `json:"is_dir"`
	Modified   string `json:"modified_at,omitempty"`
	ParentPath string `json:"-"`
	Metadata   struct {
		ClientMTime int64 `json:"client_mtime"`
	} `json:"custom_metadata,omitempty"`
}

// List lists a document library or folder. An empty ID lists document libraries.
func (c *Client) List(ctx context.Context, id string) ([]Entry, error) {
	entries := make([]Entry, 0)
	if id == "" {
		if err := c.json(ctx, http.MethodGet, efast+"entry-doc-lib", nil, &entries); err != nil {
			return nil, err
		}
		for i := range entries {
			entries[i].IsDir = true
		}
		return entries, nil
	}
	marker := ""
	seen := make(map[string]bool)
	for {
		var page struct {
			Dirs  []Entry `json:"dirs"`
			Files []Entry `json:"files"`
			Next  string  `json:"next_marker"`
		}
		query := url.Values{"limit": {"1000"}, "sort": {"name"}, "direction": {"asc"}, "permission_attributes_required": {"false"}}
		if marker != "" {
			query.Set("marker", marker)
		}
		encodedID := strings.ReplaceAll(url.QueryEscape(gns(id)), "+", "%20")
		endpoint := efast + "folders/" + encodedID + "/sub_objects?" + query.Encode()
		if err := c.json(ctx, http.MethodGet, endpoint, nil, &page); err != nil {
			return nil, err
		}
		for i := range page.Dirs {
			page.Dirs[i].IsDir = true
		}
		entries = append(entries, page.Dirs...)
		entries = append(entries, page.Files...)
		if page.Next == "" {
			return entries, nil
		}
		if seen[page.Next] {
			return nil, errors.New("folder listing repeated a page marker")
		}
		seen[page.Next] = true
		marker = page.Next
	}
}

func gns(id string) string {
	if id == "" || strings.HasPrefix(id, "gns://") {
		return id
	}
	return "gns://" + id
}

// Resolve walks a library-relative path from the virtual root, using exact names.
func (c *Client) Resolve(ctx context.Context, path string) (Entry, error) {
	return c.ResolveFrom(ctx, Entry{IsDir: true}, path)
}

// ResolveFrom walks a slash-separated path relative to a directory or virtual root.
func (c *Client) ResolveFrom(ctx context.Context, entry Entry, path string) (Entry, error) {
	path = strings.Trim(path, "/")
	if path == "" {
		return entry, nil
	}
	for _, name := range strings.Split(path, "/") {
		if name == "" || name == "." || name == ".." {
			return Entry{}, fmt.Errorf("invalid path component %q", name)
		}
		if !entry.IsDir {
			return Entry{}, fmt.Errorf("%q is not a directory: %w", entry.Name, fs.ErrNotExist)
		}
		entries, err := c.List(ctx, entry.ID)
		if err != nil {
			return Entry{}, err
		}
		var found Entry
		for _, item := range entries {
			if item.Name != name {
				continue
			}
			if found.ID != "" {
				return Entry{}, fmt.Errorf("ambiguous path component %q; use its document ID: %w", name, fs.ErrExist)
			}
			found = item
		}
		if found.ID == "" {
			return Entry{}, fmt.Errorf("cannot find %q in %q: %w", name, path, fs.ErrNotExist)
		}
		entry = found
	}
	return entry, nil
}
