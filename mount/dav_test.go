package mount

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bdwp/disk"
)

type readBackend struct {
	backend
}

func (readBackend) ResolveFrom(_ context.Context, root disk.Entry, name string) (disk.Entry, error) {
	switch name {
	case "/", "":
		return root, nil
	case "/first":
		return disk.Entry{ID: "first", Name: "first", Size: 3, Revision: "r1"}, nil
	default:
		return disk.Entry{}, fs.ErrNotExist
	}
}

func (readBackend) List(context.Context, string) ([]disk.Entry, error) {
	return []disk.Entry{
		{ID: "first", Name: "first", Size: 3, Revision: "r1"},
		{ID: "second", Name: "中文.txt", Size: 5, Revision: "r2"},
	}, nil
}

func (readBackend) OpenRange(_ context.Context, entry disk.Entry, offset, length int64) (io.ReadCloser, error) {
	if entry.ID != "first" || offset != 1 || length != 2 {
		return nil, fs.ErrInvalid
	}
	return io.NopCloser(strings.NewReader("bc")), nil
}

func request(g *Gateway, method, path, token string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func TestMountListsExtensionlessFiles(t *testing.T) {
	handler := New(readBackend{}, disk.Entry{ID: "library", IsDir: true}, "key", false)
	w := request(handler, "PROPFIND", "/", "key", map[string]string{"Depth": "1"})
	body := w.Body.String()
	if w.Code != http.StatusMultiStatus || !strings.Contains(body, "/first") ||
		!strings.Contains(body, "%E4%B8%AD%E6%96%87.txt") || !strings.HasSuffix(body, "</D:multistatus>") {
		t.Fatalf("incomplete directory output: %d %s", w.Code, body)
	}
}

func TestMountAccessAndRanges(t *testing.T) {
	handler := New(readBackend{}, disk.Entry{ID: "library", IsDir: true}, "key", true)
	if w := request(handler, http.MethodGet, "/first", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", w.Code)
	}
	if w := request(handler, http.MethodPut, "/first", "key", nil); w.Code != http.StatusForbidden {
		t.Fatalf("read-only PUT status = %d", w.Code)
	}
	w := request(handler, http.MethodGet, "/first", "key", map[string]string{"Range": "bytes=-2"})
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Range") != "bytes 1-2/3" || w.Body.String() != "bc" {
		t.Fatalf("partial GET: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	w = request(handler, http.MethodGet, "/first", "key", map[string]string{"Range": "bytes=5-"})
	if w.Code != http.StatusRequestedRangeNotSatisfiable || w.Header().Get("Content-Range") != "bytes */3" {
		t.Fatalf("invalid range response: %d %v", w.Code, w.Header())
	}
}
