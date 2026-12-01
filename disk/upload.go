package disk

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	desktopPartSize = 20 << 20
	uploadProbeSize = 200 << 10
)

type UploadOptions struct {
	ParentID string
	Name     string
	Size     int64
	ModTime  time.Time
	// Replace creates a new revision of an existing file.
	Replace *Entry
	// RejectDuplicate makes a new upload report a filename conflict.
	RejectDuplicate bool
}

type uploadTicket struct {
	ID       string   `json:"docid"`
	Revision string   `json:"rev"`
	Name     string   `json:"name"`
	UploadID string   `json:"uploadid"`
	Request  []string `json:"authrequest"`
}

func (t uploadTicket) valid() bool { return t.ID != "" && t.Revision != "" }

// Upload creates a file using the desktop client's duplicate name policy.
// src must remain unchanged during the upload and support concurrent
// random-access reads for multipart uploads.
func (c *Client) Upload(ctx context.Context, src io.ReaderAt, opts UploadOptions) (Entry, error) {
	if opts.ParentID == "" || opts.Size < 0 || !validName(opts.Name) {
		return Entry{}, errors.New("upload requires a parent directory, valid filename and non-negative size")
	}
	params := map[string]any{
		"docid": gns(opts.ParentID), "name": opts.Name, "length": opts.Size,
		"ondup": 2, "client_mtime": opts.ModTime.UnixMicro(), "csflevel": 0,
	}
	if opts.Replace != nil {
		if opts.Replace.ID == "" || opts.Replace.Revision == "" || opts.Replace.IsDir {
			return Entry{}, errors.New("replacement requires an existing file revision")
		}
		params["docid"] = gns(opts.Replace.ID)
		params["editedrev"] = opts.Replace.Revision
		delete(params, "name")
		delete(params, "ondup")
	} else if opts.RejectDuplicate {
		params["ondup"] = 1
	}
	checksums, match, err := c.prepareUpload(ctx, src, opts.Size, opts.Replace == nil)
	if err != nil {
		return Entry{}, err
	}
	var ticket uploadTicket
	if match {
		ticket, err = c.dedup(ctx, params, checksums)
		if err != nil {
			return Entry{}, err
		}
	}
	if !ticket.valid() {
		if opts.Size <= desktopPartSize {
			ticket, err = c.uploadSingle(ctx, src, opts, params)
		} else {
			ticket, err = c.uploadParts(ctx, src, opts.Size, params)
		}
		if err != nil {
			return Entry{}, err
		}
		end := map[string]any{
			"docid": gns(ticket.ID), "rev": ticket.Revision, "csflevel": 0,
			"md5": checksums.md5, "crc32": checksums.crc32, "slice_md5": checksums.sliceMD5,
		}
		if err = c.json(ctx, http.MethodPost, efast+"file/osendupload", end, nil); err != nil {
			return Entry{}, fmt.Errorf("commit upload: %w", err)
		}
	}
	name := ticket.Name
	if name == "" {
		name = opts.Name
	}
	return Entry{ID: gns(ticket.ID), Revision: ticket.Revision, Name: name, Size: opts.Size}, nil
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

type uploadChecksums struct {
	md5, crc32, sliceMD5 string
}

func (c *Client) prepareUpload(ctx context.Context, src io.ReaderAt, size int64, probeInstant bool) (uploadChecksums, bool, error) {
	source := contextReader{ctx, io.NewSectionReader(src, 0, size)}
	md := md5.New()
	crc := crc32.NewIEEE()
	writer := io.MultiWriter(md, crc)
	prefixSize := min(size, uploadProbeSize)
	if _, err := io.CopyN(writer, source, prefixSize); err != nil {
		return uploadChecksums{}, false, err
	}
	sliceMD5 := fmt.Sprintf("%x", md.Sum(nil))
	var probe struct {
		Match bool `json:"match"`
	}
	if probeInstant {
		input := map[string]any{"slice_md5": sliceMD5, "length": size}
		if err := c.json(ctx, http.MethodPost, efast+"file/predupload", input, &probe); err != nil {
			return uploadChecksums{}, false, err
		}
	}
	if _, err := io.CopyN(writer, source, size-prefixSize); err != nil {
		return uploadChecksums{}, false, err
	}
	return uploadChecksums{md5: fmt.Sprintf("%x", md.Sum(nil)), crc32: fmt.Sprintf("%08x", crc.Sum32()), sliceMD5: sliceMD5}, probe.Match, nil
}

func (c *Client) dedup(ctx context.Context, params map[string]any, checksums uploadChecksums) (uploadTicket, error) {
	input := make(map[string]any, len(params)+2)
	for key, value := range params {
		input[key] = value
	}
	input["md5"] = checksums.md5
	input["crc32"] = checksums.crc32
	var result struct {
		uploadTicket
		Success bool `json:"success"`
	}
	if err := c.json(ctx, http.MethodPost, efast+"file/dupload", input, &result); err != nil {
		return uploadTicket{}, err
	}
	if !result.Success {
		return uploadTicket{}, nil
	}
	if !result.valid() {
		return uploadTicket{}, errors.New("instant upload did not return a document ID and revision")
	}
	return result.uploadTicket, nil
}

func (c *Client) uploadSingle(ctx context.Context, src io.ReaderAt, opts UploadOptions, params map[string]any) (uploadTicket, error) {
	params["reqmethod"] = http.MethodPost
	params["reqhost"] = c.origin.Host
	params["usehttps"] = true
	var ticket uploadTicket
	if err := c.json(ctx, http.MethodPost, efast+"file/osbeginupload", params, &ticket); err != nil {
		return ticket, err
	}
	if !ticket.valid() || len(ticket.Request) < 2 {
		return ticket, errors.New("invalid single upload ticket")
	}
	fields, err := signedFields(ticket.Request)
	if err != nil {
		return ticket, err
	}
	var head bytes.Buffer
	writer := multipart.NewWriter(&head)
	for _, field := range fields {
		if err = writer.WriteField(field.name, field.value); err != nil {
			return ticket, err
		}
	}
	if _, err = writer.CreateFormFile("file", opts.Name); err != nil {
		return ticket, err
	}
	headSize := head.Len()
	if err = writer.Close(); err != nil {
		return ticket, err
	}
	form := head.Bytes()
	body := io.MultiReader(bytes.NewReader(form[:headSize]), io.NewSectionReader(src, 0, opts.Size), bytes.NewReader(form[headSize:]))
	res, err := c.storage(ctx, "upload", http.MethodPost, ticket.Request, false, body, int64(len(form))+opts.Size, writer.FormDataContentType())
	if err != nil {
		return ticket, err
	}
	return ticket, finishStorage(res)
}

type partLimits struct {
	Min   int64 `json:"partminsize"`
	Max   int64 `json:"partmaxsize"`
	Count int64 `json:"partmaxnum"`
}

func (l partLimits) sizeFor(size int64) (int64, error) {
	if l.Min <= 0 || l.Max < l.Min || l.Count <= 0 {
		return 0, errors.New("invalid server multipart limits")
	}
	size = max(l.Min, min(desktopPartSize, l.Max), 1+(size-1)/l.Count)
	if size > l.Max {
		return 0, errors.New("file exceeds the server multipart size limit")
	}
	return size, nil
}

func (c *Client) uploadParts(ctx context.Context, src io.ReaderAt, size int64, params map[string]any) (uploadTicket, error) {
	var ticket uploadTicket
	var limits partLimits
	if err := c.json(ctx, http.MethodPost, efast+"file/osoption", map[string]any{}, &limits); err != nil {
		return ticket, err
	}
	partSize, err := limits.sizeFor(size)
	if err != nil {
		return ticket, err
	}
	count := 1 + (size-1)/partSize
	if count > 100_000 {
		return ticket, errors.New("too many upload parts")
	}
	if err = c.json(ctx, http.MethodPost, efast+"file/osinitmultiupload", params, &ticket); err != nil {
		return ticket, err
	}
	if !ticket.valid() || ticket.UploadID == "" {
		return ticket, errors.New("invalid multipart upload ticket")
	}
	input := map[string]any{"docid": gns(ticket.ID), "rev": ticket.Revision, "uploadid": ticket.UploadID, "reqhost": c.origin.Host, "usehttps": true}
	sign := func(ctx context.Context, parts string) (map[string][]string, error) {
		payload := make(map[string]any, len(input)+1)
		for key, value := range input {
			payload[key] = value
		}
		payload["parts"] = parts
		var signed struct {
			Requests map[string][]string `json:"authrequests"`
		}
		err := c.json(ctx, http.MethodPost, efast+"file/osuploadpart", payload, &signed)
		return signed.Requests, err
	}
	requests, err := sign(ctx, fmt.Sprintf("1-%d", count))
	if err != nil {
		return ticket, err
	}
	parts := make([][2]any, count)
	partCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(3, count) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for partCtx.Err() == nil {
				number := next.Add(1)
				if number > count {
					return
				}
				key := strconv.FormatInt(number, 10)
				offset := (number - 1) * partSize
				length := min(partSize, size-offset)
				put := func(request []string) (string, error) {
					return c.putPart(partCtx, request, io.NewSectionReader(src, offset, length), length)
				}
				tag, err := put(requests[key])
				var apiErr *APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
					var updated map[string][]string
					updated, err = sign(partCtx, key+"-"+key)
					if err == nil {
						tag, err = put(updated[key])
					}
				}
				if err != nil {
					cancel(fmt.Errorf("upload part %d: %w", number, err))
					return
				}
				parts[number-1] = [2]any{tag, length}
			}
		}()
	}
	workers.Wait()
	if err = context.Cause(partCtx); err != nil {
		return ticket, err
	}
	partInfo := make(map[string][2]any, count)
	for i, part := range parts {
		partInfo[strconv.Itoa(i+1)] = part
	}
	input["partinfo"] = partInfo
	return ticket, c.completeParts(ctx, input)
}

func (c *Client) putPart(ctx context.Context, signed []string, body io.Reader, length int64) (string, error) {
	res, err := c.storage(ctx, "storage part", http.MethodPut, signed, true, body, length, "")
	if err != nil {
		return "", err
	}
	tag := res.Header.Get("ETag")
	if err = finishStorage(res); err != nil {
		return "", err
	}
	if tag == "" {
		return "", errors.New("storage part has no ETag")
	}
	return tag, nil
}

func (c *Client) completeParts(ctx context.Context, input map[string]any) error {
	data, contentType, err := c.call(ctx, http.MethodPost, efast+"file/oscompleteupload", input)
	if err != nil {
		return err
	}
	body, signed, err := completionParts(data, contentType)
	if err != nil {
		return err
	}
	res, err := c.storage(ctx, "merge parts", http.MethodPost, signed, true, bytes.NewReader(body), int64(len(body)), "")
	if err != nil {
		return err
	}
	return finishStorage(res)
}

func completionParts(data []byte, contentType string) ([]byte, []string, error) {
	if media, params, err := mime.ParseMediaType(contentType); err == nil && strings.HasPrefix(media, "multipart/") && params["boundary"] != "" {
		reader := multipart.NewReader(bytes.NewReader(data), params["boundary"])
		var parts [][]byte
		for len(parts) < 2 {
			part, err := reader.NextRawPart()
			if err != nil {
				break
			}
			content, err := io.ReadAll(part)
			if err != nil {
				break
			}
			parts = append(parts, content)
		}
		if len(parts) == 2 {
			if _, err := reader.NextRawPart(); err == io.EOF {
				return decodeCompletion(parts[0], parts[1])
			}
		}
	}
	// AnyShare also sends two bare sections delimited by boundary lines,
	// without MIME part headers.
	data = bytes.TrimSpace(data)
	line, rest, ok := bytes.Cut(data, []byte("\n"))
	boundary := bytes.TrimSuffix(line, []byte("\r"))
	if !ok || !bytes.HasPrefix(boundary, []byte("--")) || len(boundary) <= 2 || len(boundary) > 72 {
		return nil, nil, errors.New("invalid multipart completion boundary")
	}
	delimiter := append([]byte("\n"), boundary...)
	body, tail, ok := bytes.Cut(rest, delimiter)
	if !ok {
		return nil, nil, errors.New("missing multipart completion metadata")
	}
	tail = bytes.TrimPrefix(bytes.TrimPrefix(tail, []byte("\r")), []byte("\n"))
	metadata, end, ok := bytes.Cut(tail, delimiter)
	if !ok || (len(bytes.TrimSpace(end)) != 0 && !bytes.Equal(bytes.TrimSpace(end), []byte("--"))) {
		return nil, nil, errors.New("missing multipart completion terminator")
	}
	return decodeCompletion(bytes.TrimSuffix(body, []byte("\r")), metadata)
}

func decodeCompletion(body, metadata []byte) ([]byte, []string, error) {
	var signed struct {
		Request []string `json:"authrequest"`
	}
	if len(body) == 0 || json.Unmarshal(metadata, &signed) != nil || len(signed.Request) < 2 {
		return nil, nil, errors.New("invalid multipart completion response")
	}
	return body, signed.Request, nil
}
