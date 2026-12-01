package mount

import (
	"context"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"bdwp/disk"
	"golang.org/x/net/webdav"
)

// metadataFS supplies WebDAV properties from a single request's directory listing.
// File bytes and mutations are handled by Gateway.
type metadataFS struct {
	g       *Gateway
	entries map[string]disk.Entry
}

func (m *metadataFS) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	name = path.Clean("/" + strings.TrimPrefix(name, "/"))
	entry, ok := m.entries[name]
	if !ok {
		var err error
		entry, err = m.g.resolve(ctx, name)
		if err != nil {
			return nil, err
		}
		m.entries[name] = entry
	}
	return entryInfo{name: path.Base(name), Entry: entry}, nil
}

func (m *metadataFS) OpenFile(ctx context.Context, name string, flags int, _ os.FileMode) (webdav.File, error) {
	if flags != os.O_RDONLY {
		return nil, fs.ErrPermission
	}
	info, err := m.Stat(ctx, name)
	if err != nil {
		return nil, err
	}
	name = path.Clean("/" + strings.TrimPrefix(name, "/"))
	return &metadataFile{info: info.(entryInfo), path: name, fs: m, ctx: ctx}, nil
}

func (*metadataFS) Mkdir(context.Context, string, os.FileMode) error { return fs.ErrPermission }
func (*metadataFS) RemoveAll(context.Context, string) error          { return fs.ErrPermission }
func (*metadataFS) Rename(context.Context, string, string) error     { return fs.ErrPermission }

type entryInfo struct {
	name string
	disk.Entry
}

func (e entryInfo) Name() string       { return e.name }
func (e entryInfo) Size() int64        { return max(0, e.Entry.Size) }
func (e entryInfo) IsDir() bool        { return e.Entry.IsDir }
func (e entryInfo) Sys() any           { return nil }
func (e entryInfo) ModTime() time.Time { return modTime(e.Entry) }
func (e entryInfo) ContentType(context.Context) (string, error) {
	if kind := mime.TypeByExtension(path.Ext(e.name)); kind != "" {
		return kind, nil
	}
	return "application/octet-stream", nil
}
func (e entryInfo) ETag(context.Context) (string, error) {
	if e.Revision == "" {
		return "", webdav.ErrNotImplemented
	}
	return strconv.Quote(e.Revision), nil
}
func (e entryInfo) Mode() os.FileMode {
	if e.IsDir() {
		return os.ModeDir | 0755
	}
	return 0644
}

func modTime(e disk.Entry) time.Time {
	if e.Metadata.ClientMTime > 0 {
		return time.UnixMicro(e.Metadata.ClientMTime)
	}
	value, _ := time.Parse(time.RFC3339Nano, e.Modified)
	return value
}

type metadataFile struct {
	info     entryInfo
	path     string
	fs       *metadataFS
	ctx      context.Context
	loaded   bool
	children []os.FileInfo
}

func (f *metadataFile) Close() error                   { return nil }
func (f *metadataFile) Stat() (os.FileInfo, error)     { return f.info, nil }
func (f *metadataFile) Read([]byte) (int, error)       { return 0, io.EOF }
func (f *metadataFile) Write([]byte) (int, error)      { return 0, fs.ErrPermission }
func (f *metadataFile) Seek(int64, int) (int64, error) { return 0, fs.ErrInvalid }

func (f *metadataFile) Readdir(count int) ([]os.FileInfo, error) {
	if !f.info.IsDir() {
		return nil, fs.ErrInvalid
	}
	if !f.loaded {
		entries, err := f.fs.g.disk.List(f.ctx, f.info.ID)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]bool, len(entries))
		for _, child := range entries {
			if child.Name == "" || child.Name == "." || child.Name == ".." || strings.ContainsAny(child.Name, "/\\\x00\r\n") {
				continue
			}
			// Ambiguous names cannot be resolved safely by an OS path.
			if seen[child.Name] {
				return nil, fs.ErrExist
			}
			seen[child.Name] = true
			f.fs.entries[path.Join(f.path, child.Name)] = child
			f.children = append(f.children, entryInfo{name: child.Name, Entry: child})
		}
		f.loaded = true
	}
	if count <= 0 {
		children := f.children
		f.children = nil
		return children, nil
	}
	if len(f.children) == 0 {
		return nil, io.EOF
	}
	n := min(count, len(f.children))
	children := f.children[:n]
	f.children = f.children[n:]
	return children, nil
}
