package disk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Download streams the selected revision into dst. A blank revision selects
// the latest version. The caller owns dst and any cleanup after an error.
func (c *Client) Download(ctx context.Context, file Entry, dst io.Writer) error {
	res, expected, err := c.download(ctx, file, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	size, err := io.Copy(dst, res.Body)
	if err != nil {
		return err
	}
	if expected != nil && size != *expected {
		return fmt.Errorf("download length mismatch: got %d, expected %d", size, *expected)
	}
	return nil
}

// OpenRange opens the selected revision. A negative length requests the full file.
func (c *Client) OpenRange(ctx context.Context, file Entry, offset, length int64) (io.ReadCloser, error) {
	var header, contentRange string
	if length >= 0 {
		if offset < 0 || length == 0 || offset >= file.Size || length > file.Size-offset {
			return nil, errors.New("invalid download byte range")
		}
		end := offset + length - 1
		header = fmt.Sprintf("bytes=%d-%d", offset, end)
		contentRange = fmt.Sprintf("bytes %d-%d/%d", offset, end, file.Size)
	} else if offset != 0 {
		return nil, errors.New("full downloads must start at zero")
	}
	res, size, err := c.download(ctx, file, header)
	if err != nil {
		return nil, err
	}
	if (length >= 0 && (res.StatusCode != http.StatusPartialContent ||
		res.Header.Get("Content-Range") != contentRange)) ||
		(length < 0 && (res.StatusCode != http.StatusOK || size != nil && *size != file.Size)) {
		res.Body.Close()
		return nil, errors.New("storage returned an unexpected download range or size")
	}
	return res.Body, nil
}

func (c *Client) download(ctx context.Context, file Entry, byteRange string) (*http.Response, *int64, error) {
	if file.ID == "" || file.IsDir {
		return nil, nil, errors.New("download requires a file")
	}
	var signed struct {
		Request   []string `json:"authrequest"`
		Size      *int64   `json:"size"`
		Watermark bool     `json:"need_watermark"`
	}
	input := map[string]any{
		"docid": gns(file.ID), "rev": file.Revision, "savename": file.Name,
		"authtype": "QUERY_STRING", "reqhost": c.origin.Host, "usehttps": true,
	}
	if err := c.json(ctx, http.MethodPost, efast+"file/osdownload", input, &signed); err != nil {
		return nil, nil, err
	}
	if signed.Watermark {
		return nil, nil, errors.New("此文件需要水印处理，当前请使用官方客户端或网页下载")
	}
	res, err := c.storageRange(ctx, "download", http.MethodGet, signed.Request, false, nil, 0, "", byteRange)
	return res, signed.Size, err
}

type signedField struct{ name, value string }

func signedFields(request []string) ([]signedField, error) {
	fields := make([]signedField, 0, len(request)-2)
	for _, line := range request[2:] {
		name, value, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" || strings.ContainsAny(line, "\r\n") {
			return nil, errors.New("invalid signed storage field")
		}
		if !strings.EqualFold(name, "x-as-userid") {
			fields = append(fields, signedField{name, strings.TrimSpace(value)})
		}
	}
	return fields, nil
}

func (c *Client) storage(ctx context.Context, operation, method string, signed []string, useHeaders bool, body io.Reader, length int64, contentType string) (*http.Response, error) {
	return c.storageRange(ctx, operation, method, signed, useHeaders, body, length, contentType, "")
}

func (c *Client) storageRange(ctx context.Context, operation, method string, signed []string, useHeaders bool, body io.Reader, length int64, contentType, byteRange string) (*http.Response, error) {
	if len(signed) < 2 || signed[0] != method {
		return nil, fmt.Errorf("%s: invalid signed storage method", operation)
	}
	target, err := url.Parse(signed[1])
	if err != nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" ||
		(target.Scheme != "https" && (target.Scheme != "http" || c.origin.Scheme != "http")) {
		return nil, fmt.Errorf("%s: invalid signed storage URL", operation)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid storage request", operation)
	}
	if body != nil {
		req.ContentLength = length
		if length == 0 {
			req.Body = http.NoBody
		}
	}
	if useHeaders {
		fields, err := signedFields(signed)
		if err != nil {
			return nil, err
		}
		for _, field := range fields {
			if strings.EqualFold(field.name, "Host") {
				req.Host = field.value
			} else {
				req.Header.Add(field.name, field.value)
			}
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if method == http.MethodGet && req.Header.Get("Accept-Encoding") == "" {
		req.Header.Set("Accept-Encoding", "identity")
	}
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	res, err := c.storageHTTP.Do(req)
	if err != nil {
		var httpErr *url.Error
		if errors.As(err, &httpErr) {
			err = httpErr.Err
		}
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, &APIError{Operation: operation, Status: res.StatusCode}
	}
	return res, nil
}

func finishStorage(res *http.Response) error {
	defer res.Body.Close()
	_, err := io.Copy(io.Discard, res.Body)
	return err
}
