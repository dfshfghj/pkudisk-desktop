package disk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// LibraryGroup is a section of the AnyShare document library tree.
type LibraryGroup struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Entries  []Entry        `json:"doc_libs"`
	Subtypes []LibraryGroup `json:"subtypes"`
}

func (c *Client) LibraryGroups(ctx context.Context) ([]LibraryGroup, error) {
	var groups []LibraryGroup
	err := c.json(ctx, http.MethodGet, efast+"classified-entry-doc-libs", nil, &groups)
	for _, group := range groups {
		markLibraries(group)
	}
	return groups, err
}

func markLibraries(group LibraryGroup) {
	for i := range group.Entries {
		group.Entries[i].IsDir = true
	}
	for _, child := range group.Subtypes {
		markLibraries(child)
	}
}

type SearchPage struct {
	Entries []Entry
	Total   int
	Next    int
}

type Favorite struct {
	Entry
	Category string
}

// Favorites lists bookmarked documents and categories. Pass an empty category for the root.
func (c *Client) Favorites(ctx context.Context, category string) ([]Favorite, error) {
	if category == "" {
		category = "0"
	}
	type document struct {
		Entry
		DocID    string          `json:"docid"`
		Modified json.RawMessage `json:"modified"`
	}
	var response []struct {
		Type     string   `json:"type"`
		File     document `json:"file"`
		Folder   document `json:"folder"`
		Category struct {
			ID   json.RawMessage `json:"id"`
			Name string          `json:"name"`
		} `json:"category"`
	}
	query := url.Values{
		"category_id": {category}, "display_object": {"true"}, "display_category": {"true"},
		"order_mode": {"mix"}, "order_by": {"create_desc"},
	}
	const endpoint = "/api/doc-center/favorites/category-list"
	if err := c.json(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil, &response); err != nil {
		return nil, err
	}
	var entries []Favorite
	for _, item := range response {
		var doc document
		switch item.Type {
		case "category":
			id := strings.Trim(string(item.Category.ID), "\"")
			if id != "" && id != "null" {
				entries = append(entries, Favorite{
					Entry:    Entry{ID: "favorite-category:" + id, Name: item.Category.Name, IsDir: true},
					Category: id,
				})
			}
			continue
		case "folder":
			doc = item.Folder
			doc.IsDir = true
		case "file":
			doc = item.File
		default:
			continue
		}
		if doc.DocID != "" {
			doc.ID = doc.DocID
		}
		if doc.Entry.Modified == "" {
			doc.Entry.Modified = searchModified(doc.Modified)
		}
		if doc.ID != "" {
			doc.ID = gns(doc.ID)
			entries = append(entries, Favorite{Entry: doc.Entry})
		}
	}
	return entries, nil
}

// Search finds matching file and directory names. An empty scope searches all libraries.
func (c *Client) Search(ctx context.Context, keyword, scope string, start int) (SearchPage, error) {
	ranges := []string{}
	if scope != "" {
		ranges = append(ranges, gns(scope)+"*")
	}
	input := map[string]any{
		"quick_search": true, "dimension": []string{"basename"}, "keyword": keyword,
		"rows": 25, "range": ranges, "start": start, "type": "doc",
	}
	var response struct {
		Files []struct {
			ID       string          `json:"doc_id"`
			Basename string          `json:"basename"`
			Ext      string          `json:"extension"`
			Type     string          `json:"type"`
			Size     int64           `json:"size"`
			Modified json.RawMessage `json:"modified_at"`
			Parent   string          `json:"parent_path"`
		} `json:"files"`
		Hits int `json:"hits"`
		Next int `json:"next"`
	}
	const endpoint = "/api/ecosearch/v1/file-search"
	if err := c.json(ctx, http.MethodPost, endpoint, input, &response); err != nil {
		return SearchPage{}, err
	}
	page := SearchPage{Total: response.Hits, Next: response.Next}
	if page.Next <= start || page.Next >= page.Total {
		page.Next = 0
	}
	for _, file := range response.Files {
		if file.ID == "" {
			continue
		}
		page.Entries = append(page.Entries, Entry{
			ID: gns(file.ID), Name: file.Basename + file.Ext, Size: file.Size,
			IsDir:    file.Size < 0 || file.Type == "folder" || file.Type == "dir",
			Modified: searchModified(file.Modified), ParentPath: file.Parent,
		})
	}
	return page, nil
}

func searchModified(raw json.RawMessage) string {
	value := strings.Trim(string(raw), "\"")
	n, err := strconv.ParseInt(value, 10, 64)
	switch {
	case err != nil:
		if value == "null" {
			return ""
		}
		return value
	case n <= 0:
		return ""
	case n >= 1_000_000_000_000_000:
		return time.UnixMicro(n).UTC().Format(time.RFC3339Nano)
	case n >= 1_000_000_000_000:
		return time.UnixMilli(n).UTC().Format(time.RFC3339Nano)
	default:
		return time.Unix(n, 0).UTC().Format(time.RFC3339Nano)
	}
}

// NamePath resolves an ID into the library-relative path used by AnyShare.
func (c *Client) NamePath(ctx context.Context, id string) (string, error) {
	var response struct {
		Path string `json:"namepath"`
	}
	err := c.json(ctx, http.MethodPost, efast+"file/convertpath", map[string]string{"docid": gns(id)}, &response)
	return strings.Trim(response.Path, "/"), err
}
