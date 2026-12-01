// Package mount serves a PKU Disk directory over a local WebDAV endpoint.
package mount

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"bdwp/disk"
	"golang.org/x/net/webdav"
)

type backend interface {
	ResolveFrom(context.Context, disk.Entry, string) (disk.Entry, error)
	List(context.Context, string) ([]disk.Entry, error)
	OpenRange(context.Context, disk.Entry, int64, int64) (io.ReadCloser, error)
	Upload(context.Context, io.ReaderAt, disk.UploadOptions) (disk.Entry, error)
	Mkdir(context.Context, string, string) error
	Remove(context.Context, disk.Entry) error
	Rename(context.Context, disk.Entry, string) error
	Move(context.Context, disk.Entry, string) error
}

type Gateway struct {
	disk      backend
	root      disk.Entry
	bearer    string
	readOnly  bool
	locks     webdav.LockSystem
	mutations sync.Mutex
}

// New returns a WebDAV handler intended to be bound to the loopback interface.
func New(client backend, root disk.Entry, bearer string, readOnly bool) *Gateway {
	return &Gateway{disk: client, root: root, bearer: "Bearer " + bearer, readOnly: readOnly, locks: webdav.NewMemLS()}
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(g.bearer)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	name, err := cleanPath(r.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("DAV", "1")
		methods := "OPTIONS, GET, HEAD, PROPFIND"
		if !g.readOnly {
			methods += ", PUT, MKCOL, DELETE, MOVE"
		}
		w.Header().Set("Allow", methods)
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		if depth := r.Header.Get("Depth"); depth != "0" && depth != "1" {
			http.Error(w, "only WebDAV Depth 0 and 1 are supported", http.StatusForbidden)
			return
		}
		handler := webdav.Handler{
			FileSystem: &metadataFS{g: g, entries: make(map[string]disk.Entry)},
			LockSystem: g.locks,
		}
		handler.ServeHTTP(w, r)
	case http.MethodGet, http.MethodHead:
		g.read(w, r, name)
	case http.MethodPut, "MKCOL", http.MethodDelete, "MOVE":
		if g.readOnly || g.protected(name) {
			http.Error(w, "this path is read-only", http.StatusForbidden)
			return
		}
		g.mutations.Lock()
		defer g.mutations.Unlock()
		if err := r.Context().Err(); err != nil {
			return
		}
		switch r.Method {
		case http.MethodPut:
			g.put(w, r, name)
		case "MKCOL":
			g.mkdir(w, r, name)
		case http.MethodDelete:
			g.remove(w, r, name)
		case "MOVE":
			g.move(w, r, name)
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func cleanPath(u *url.URL) (string, error) {
	name := strings.TrimSuffix(u.Path, "/")
	if name == "" {
		return "/", nil
	}
	if !strings.HasPrefix(name, "/") || name != path.Clean(name) || strings.ContainsAny(name, "\\\x00\r\n") ||
		strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return "", errors.New("invalid WebDAV path")
	}
	return name, nil
}

func (g *Gateway) protected(name string) bool {
	return name == "/" || g.root.ID == "" && path.Dir(name) == "/"
}

func (g *Gateway) resolve(ctx context.Context, name string) (disk.Entry, error) {
	return g.disk.ResolveFrom(ctx, g.root, name)
}

func davError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var api *disk.APIError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		status = http.StatusNotFound
	case errors.Is(err, fs.ErrExist):
		status = http.StatusConflict
	case errors.Is(err, fs.ErrPermission):
		status = http.StatusForbidden
	case errors.As(err, &api):
		switch api.Code {
		case "403002039", "403002040", "404002005":
			status = http.StatusConflict
		default:
			switch api.Status {
			case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed, http.StatusTooManyRequests:
				status = api.Status
			}
		}
	}
	http.Error(w, err.Error(), status)
}

func (g *Gateway) read(w http.ResponseWriter, r *http.Request, name string) {
	e, err := g.resolve(r.Context(), name)
	if err != nil {
		davError(w, err)
		return
	}
	if e.IsDir {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
		} else {
			http.Error(w, "use PROPFIND to list directories", http.StatusMethodNotAllowed)
		}
		return
	}
	offset, length, err := parseRange(r.Header.Get("Range"), e.Size)
	if err != nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", e.Size))
		http.Error(w, err.Error(), http.StatusRequestedRangeNotSatisfiable)
		return
	}
	var body io.ReadCloser
	if r.Method == http.MethodGet {
		body, err = g.disk.OpenRange(r.Context(), e, offset, length)
		if err != nil {
			davError(w, err)
			return
		}
		defer body.Close()
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Accept-Ranges", "bytes")
	if mt := modTime(e); !mt.IsZero() {
		w.Header().Set("Last-Modified", mt.UTC().Format(http.TimeFormat))
	}
	status, size := http.StatusOK, e.Size
	if length >= 0 {
		status, size = http.StatusPartialContent, length
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, e.Size))
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(status)
	if body != nil {
		// A read error after headers causes the client to retry the incomplete body.
		_, _ = io.CopyN(w, body, size)
	}
}

func parseRange(header string, size int64) (int64, int64, error) {
	if header == "" {
		return 0, -1, nil
	}
	invalid := errors.New("invalid or unsupported byte range")
	if !strings.HasPrefix(header, "bytes=") || size <= 0 {
		return 0, 0, invalid
	}
	first, last, ok := strings.Cut(strings.TrimPrefix(header, "bytes="), "-")
	if !ok {
		return 0, 0, invalid
	}
	if first == "" {
		suffix, err := strconv.ParseInt(last, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, invalid
		}
		length := min(suffix, size)
		return size - length, length, nil
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, invalid
	}
	end := size - 1
	if last != "" {
		end, err = strconv.ParseInt(last, 10, 64)
		if err != nil || end < start {
			return 0, 0, invalid
		}
		end = min(end, size-1)
	}
	return start, end - start + 1, nil
}

func (g *Gateway) parent(w http.ResponseWriter, r *http.Request, name string) (disk.Entry, bool) {
	parent, err := g.resolve(r.Context(), path.Dir(name))
	if errors.Is(err, fs.ErrNotExist) || err == nil && (!parent.IsDir || parent.ID == "") {
		http.Error(w, "destination directory does not exist or cannot be written", http.StatusConflict)
		return disk.Entry{}, false
	}
	if err != nil {
		davError(w, err)
		return disk.Entry{}, false
	}
	return parent, true
}

func (g *Gateway) put(w http.ResponseWriter, r *http.Request, name string) {
	if r.Header.Get("Content-Range") != "" {
		http.Error(w, "partial PUT is unsupported", http.StatusBadRequest)
		return
	}
	parent, ok := g.parent(w, r, name)
	if !ok {
		return
	}
	existing, err := g.resolve(r.Context(), name)
	var replaces *disk.Entry
	if err == nil {
		if existing.IsDir {
			http.Error(w, "destination is a directory", http.StatusConflict)
			return
		}
		replaces = &existing
	} else if !errors.Is(err, fs.ErrNotExist) {
		davError(w, err)
		return
	}
	if r.Header.Get("If-None-Match") == "*" && replaces != nil {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	file, err := os.CreateTemp("", "bdwp-mount-upload-*")
	if err != nil {
		davError(w, err)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	size, err := io.Copy(file, r.Body)
	if err != nil || r.ContentLength >= 0 && size != r.ContentLength {
		http.Error(w, "failed to receive full upload body", http.StatusBadRequest)
		return
	}
	mtime := time.Now()
	if sec, err := strconv.ParseInt(r.Header.Get("X-OC-Mtime"), 10, 64); err == nil && sec > 0 {
		mtime = time.Unix(sec, 0)
	}
	_, err = g.disk.Upload(r.Context(), file, disk.UploadOptions{
		ParentID: parent.ID, Name: path.Base(name), Size: size, ModTime: mtime,
		Replace: replaces, RejectDuplicate: true,
	})
	if err != nil {
		davError(w, err)
		return
	}
	if replaces != nil {
		w.WriteHeader(http.StatusNoContent)
	} else {
		w.WriteHeader(http.StatusCreated)
	}
}

func (g *Gateway) mkdir(w http.ResponseWriter, r *http.Request, name string) {
	if r.ContentLength != 0 {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	parent, ok := g.parent(w, r, name)
	if !ok {
		return
	}
	if _, err := g.resolve(r.Context(), name); err == nil {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		davError(w, err)
		return
	}
	if err := g.disk.Mkdir(r.Context(), parent.ID, path.Base(name)); err != nil {
		davError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (g *Gateway) remove(w http.ResponseWriter, r *http.Request, name string) {
	entry, err := g.resolve(r.Context(), name)
	if err != nil {
		davError(w, err)
		return
	}
	if entry.IsDir {
		entries, err := g.disk.List(r.Context(), entry.ID)
		if err != nil {
			davError(w, err)
			return
		}
		if len(entries) != 0 {
			http.Error(w, "directory is not empty", http.StatusConflict)
			return
		}
	}
	if err := g.disk.Remove(r.Context(), entry); err != nil {
		davError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) move(w http.ResponseWriter, r *http.Request, name string) {
	target, err := url.Parse(r.Header.Get("Destination"))
	if err != nil || target.Path == "" || target.User != nil || target.Fragment != "" || target.RawQuery != "" ||
		(target.Host != "" && !strings.EqualFold(target.Host, r.Host)) || (target.Scheme != "" && target.Scheme != "http") {
		http.Error(w, "invalid WebDAV destination", http.StatusBadRequest)
		return
	}
	newName, err := cleanPath(target)
	if err != nil || g.protected(newName) || strings.HasPrefix(newName, name+"/") {
		http.Error(w, "invalid move destination", http.StatusForbidden)
		return
	}
	entry, err := g.resolve(r.Context(), name)
	if err != nil {
		davError(w, err)
		return
	}
	if newName == name {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if _, err := g.resolve(r.Context(), newName); err == nil {
		http.Error(w, "move destination already exists", http.StatusPreconditionFailed)
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		davError(w, err)
		return
	}
	switch {
	case path.Dir(name) == path.Dir(newName):
		err = g.disk.Rename(r.Context(), entry, path.Base(newName))
	case path.Base(name) == path.Base(newName):
		parent, ok := g.parent(w, r, newName)
		if !ok {
			return
		}
		err = g.disk.Move(r.Context(), entry, parent.ID)
	default:
		http.Error(w, "move and rename require separate operations", http.StatusConflict)
		return
	}
	if err != nil {
		davError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}
