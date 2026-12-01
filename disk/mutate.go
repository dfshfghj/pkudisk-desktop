package disk

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

func (c *Client) Mkdir(ctx context.Context, parentID, name string) error {
	if parentID == "" || !validName(name) {
		return errors.New("directory creation requires a parent ID and a valid name")
	}
	return c.json(ctx, http.MethodPost, efast+"dir/create",
		map[string]any{"docid": gns(parentID), "name": name, "ondup": 1}, nil)
}

func (c *Client) Remove(ctx context.Context, entry Entry) error {
	if entry.ID == "" {
		return errors.New("missing document ID")
	}
	fields := map[string]any{"docid": gns(entry.ID)}
	if entry.IsDir {
		fields["check_upload_process"] = true
	}
	return c.json(ctx, http.MethodPost, efast+entry.kind()+"/delete", fields, nil)
}

func (c *Client) Rename(ctx context.Context, entry Entry, name string) error {
	if entry.ID == "" || !validName(name) {
		return errors.New("rename requires a document ID and a valid name")
	}
	return c.json(ctx, http.MethodPost, efast+entry.kind()+"/rename",
		map[string]any{"docid": gns(entry.ID), "name": name, "ondup": 1}, nil)
}

func (c *Client) Move(ctx context.Context, entry Entry, parentID string) error {
	if entry.ID == "" || parentID == "" {
		return errors.New("move requires a source and destination ID")
	}
	return c.json(ctx, http.MethodPost, efast+entry.kind()+"/move",
		map[string]any{"docid": gns(entry.ID), "destparent": gns(parentID), "ondup": 1}, nil)
}

func (e Entry) kind() string {
	if e.IsDir {
		return "dir"
	}
	return "file"
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "\\/:\"*?<>|\r\n\x00")
}
