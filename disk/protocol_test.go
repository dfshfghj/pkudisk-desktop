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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(server *httptest.Server) *Client {
	origin, _ := url.Parse(server.URL)
	return newClient(origin, "access")
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func sendJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		panic(err)
	}
}

func requestJSON(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var data map[string]any
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		t.Errorf("decode %s: %v", r.URL.Path, err)
	}
	return data
}

func TestBrowseSearchProtocol(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ecosearch/v1/file-search":
			input := requestJSON(t, r)
			check(t, r.Method == http.MethodPost && input["keyword"] == "report" && input["start"] == float64(25), "incorrect search request: %#v", input)
			ranges, _ := input["range"].([]any)
			check(t, len(ranges) == 1 && ranges[0] == "gns://library/folder*", "incorrect scoped search range: %#v", ranges)
			_, _ = io.WriteString(w, `{"hits":60,"next":50,"files":[{"doc_id":"gns://library/folder/report","basename":"report","extension":".pdf","size":512,"modified_at":1796156387412000,"parent_path":"gns://library/folder"},{"doc_id":"library/folder/archive","basename":"archive","size":-1}]}`)
		case "/api/doc-center/favorites/category-list":
			check(t, r.Method == http.MethodGet && r.URL.Query().Get("category_id") == "0", "incorrect favorites request")
			_, _ = io.WriteString(w, `[{"type":"category","category":{"id":42,"name":"Pinned"}},{"type":"folder","folder":{"docid":"gns://library/folder","name":"Folder","modified":1796156387412000}}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := testClient(server)
	page, err := client.Search(t.Context(), "report", "library/folder", 25)
	if err != nil || len(page.Entries) != 2 || page.Total != 60 || page.Next != 50 {
		t.Fatalf("search: %+v, %v", page, err)
	}
	file := page.Entries[0]
	if file.Name != "report.pdf" || file.Modified != "2026-12-01T20:19:47.412Z" ||
		file.ParentPath != "gns://library/folder" || file.IsDir || !page.Entries[1].IsDir {
		t.Fatalf("search documents were decoded incorrectly: %+v", page.Entries)
	}
	favorites, err := client.Favorites(t.Context(), "")
	if err != nil || len(favorites) != 2 || favorites[0].Category != "42" || favorites[1].ID != "gns://library/folder" ||
		!favorites[1].IsDir || favorites[1].Modified != file.Modified {
		t.Fatalf("favorites were decoded incorrectly: %+v, %v", favorites, err)
	}
}

func TestLoginAndRefresh(t *testing.T) {
	iaaa := mockIAAA(t, nil, func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, map[string]any{"success": true, "token": "one-time+&"})
	})
	disk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/anyshare/oauth2/login":
			http.SetCookie(w, &http.Cookie{Name: "flow", Value: "test", Path: "/"})
			http.Redirect(w, r, "/oauth2/signin?login_challenge=test", http.StatusFound)
		case "/oauth2/signin":
			if r.URL.Query().Get("login_challenge") != "" {
				return
			}
			flow, err := r.Cookie("flow")
			check(t, err == nil && flow.Value == "test", "login challenge cookie missing")
			challenge, err := r.Cookie("login_challenge")
			check(t, err == nil && challenge.Value == "test", "JavaScript login_challenge cookie missing")
			check(t, r.URL.Query().Get("token") == "one-time+&" && r.URL.Query().Has("_rand"), "bad token exchange query")
			http.SetCookie(w, &http.Cookie{Name: accessCookie, Value: "access", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: refreshCookie, Value: "refresh", Path: "/"})
			http.Redirect(w, r, "/anyshare/zh-cn/homepage", http.StatusFound)
		case "/anyshare/zh-cn/homepage":
		case "/anyshare/oauth2/login/refreshToken":
			http.NotFound(w, r)
		case "/oauth2/login/refreshToken":
			refresh, err := r.Cookie(refreshCookie)
			check(t, err == nil && refresh.Value == "refresh", "refresh cookie missing")
			http.SetCookie(w, &http.Cookie{Name: accessCookie, Value: "new-access", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: refreshCookie, Value: "new-refresh", Path: "/oauth2/login"})
		case "/api/eacp/v1/user/get":
			if r.Header.Get("Authorization") == "Bearer new-access" {
				sendJSON(w, User{ID: "123", Name: "测试"})
			} else {
				sendJSON(w, map[string]string{"code": "401001001"})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer disk.Close()

	ctx := t.Context()
	auth := authEndpoints{disk.URL, iaaa.URL}
	first, err := auth.login(ctx, "user", "p+a&ss", nil)
	if err != nil || first != (Session{"access", "refresh"}) {
		t.Fatalf("login failed: %v", err)
	}
	next, err := auth.refresh(ctx, first.RefreshToken)
	if err != nil || next != (Session{"new-access", "new-refresh"}) {
		t.Fatalf("refresh failed: %v", err)
	}
	origin, _ := url.Parse(disk.URL)
	user, err := newClient(origin, next.AccessToken).WhoAmI(ctx)
	if err != nil || user.ID != "123" {
		t.Fatalf("whoami = %+v, %v", user, err)
	}
	_, err = newClient(origin, first.AccessToken).WhoAmI(ctx)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !apiErr.SessionExpired() {
		t.Fatalf("business error at HTTP 200 = %v", err)
	}
	err = responseError("refresh", http.StatusUnauthorized, []byte(`{"code":401}`))
	if !errors.As(err, &apiErr) || !apiErr.SessionExpired() {
		t.Fatalf("generic refresh error at HTTP 401 = %v", err)
	}
	err = responseError("refresh", http.StatusBadRequest, []byte(`{"code":400,"message":{"error":"invalid_grant","description":"refresh token expired"}}`))
	if !errors.As(err, &apiErr) || !apiErr.SessionExpired() {
		t.Fatalf("invalid grant at HTTP 400 = %v", err)
	}
}

func TestSameOriginWithExplicitHTTPSPort(t *testing.T) {
	base, _ := url.Parse(Origin)
	for target, want := range map[string]bool{
		"https://disk.pku.edu.cn:443/oauth2/signin": true,
		"https://disk.pku.edu.cn:444/oauth2/signin": false,
		"http://disk.pku.edu.cn:443/oauth2/signin":  false,
		"https://disk.pku.edu.cn.example.org/":      false,
	} {
		addr, _ := url.Parse(target)
		if got := sameOrigin(addr, base); got != want {
			t.Errorf("sameOrigin(%q) = %v, want %v", target, got, want)
		}
	}
}

func TestClientRenewsExpiredAccessToken(t *testing.T) {
	var oldRequests, newRequests, refreshes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case efast + "file/osendupload":
			input := requestJSON(t, r)
			check(t, r.Method == http.MethodPost && input["rev"] == "rev", "retry changed the request")
			switch r.Header.Get("Authorization") {
			case "Bearer access":
				oldRequests.Add(1)
				sendJSON(w, map[string]int{"code": 401001001})
			case "Bearer renewed":
				newRequests.Add(1)
				w.WriteHeader(http.StatusNoContent)
			default:
				t.Error("unexpected access token")
				w.WriteHeader(http.StatusUnauthorized)
			}
		case efast + "file/forbidden":
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := testClient(api)
	client.refresh = func(context.Context) (string, error) {
		refreshes.Add(1)
		return "renewed", nil
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- client.json(t.Context(), http.MethodPost, efast+"file/osendupload", map[string]string{"rev": "rev"}, nil)
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	check(t, oldRequests.Load() >= 1 && newRequests.Load() == 2 && refreshes.Load() == 1, "renews=%d old=%d new=%d", refreshes.Load(), oldRequests.Load(), newRequests.Load())
	if err := client.json(t.Context(), http.MethodGet, efast+"file/forbidden", nil, nil); err == nil {
		t.Fatal("expected forbidden error")
	}
	check(t, refreshes.Load() == 1, "refreshed on a permission error")
}

func TestResolveAndDownload(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(t, r.Header.Get("Authorization") == "" && r.Header.Get("X-As-Userid") == "", "credentials sent to storage")
		check(t, r.Method == http.MethodGet && r.URL.Query().Get("signed") == "yes", "bad download request")
		fmt.Fprint(w, "data")
	}))
	defer storage.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(t, r.Header.Get("Authorization") == "Bearer access", "missing API bearer")
		switch r.URL.EscapedPath() {
		case efast + "entry-doc-lib":
			sendJSON(w, []Entry{{ID: "lib", Name: "个人文档库"}})
		case efast + "folders/gns%3A%2F%2Flib/sub_objects":
			switch marker := r.URL.Query().Get("marker"); marker {
			case "":
				sendJSON(w, map[string]string{"next_marker": "more&+"})
			case "more&+":
				sendJSON(w, map[string]any{"files": []Entry{{ID: "gns://lib/file", Name: "你好.txt", Revision: "r1", Size: 4}}})
			default:
				t.Errorf("unexpected page marker %q", marker)
				w.WriteHeader(400)
			}
		case efast + "file/osdownload":
			input := requestJSON(t, r)
			check(t, input["docid"] == "gns://lib/file" && input["rev"] == "r1" && input["savename"] == "你好.txt", "bad osdownload input: %v", input)
			sendJSON(w, map[string]any{"size": 4, "authrequest": []string{"GET", storage.URL + "?signed=yes", "x-as-userid: skip"}})
		default:
			t.Errorf("unexpected route %s", r.URL.EscapedPath())
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := testClient(api)
	entry, err := client.Resolve(t.Context(), "/个人文档库/你好.txt")
	if err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if err := client.Download(t.Context(), entry, &dst); err != nil || dst.String() != "data" {
		t.Fatalf("download = %q, %v", dst.String(), err)
	}
}

func TestInstantAndSingleUpload(t *testing.T) {
	for _, test := range []struct {
		name           string
		match, success bool
	}{
		{name: "instant", match: true, success: true},
		{name: "probe_miss"},
		{name: "full_checksum_miss", match: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			content := []byte("bdwp instant 298")
			const expectedCRC32 = "00ca455c"
			var attempts, commits atomic.Int32
			storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				check(t, r.Method == http.MethodPost && r.ContentLength > int64(len(content)), "bad single upload transfer")
				check(t, r.Header.Get("Authorization") == "", "API bearer sent to storage")
				form, err := r.MultipartReader()
				if err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				for _, name := range []string{"key", "file"} {
					p, err := form.NextPart()
					if err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					data, err := io.ReadAll(p)
					check(t, err == nil && p.FormName() == name, "bad form field %s", p.FormName())
					if name == "key" {
						check(t, string(data) == "folder:file", "bad signed value")
					}
					if name == "file" {
						check(t, p.FileName() == "测试.txt" && bytes.Equal(data, content), "bad upload file")
					}
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer storage.Close()
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				input := requestJSON(t, r)
				switch r.URL.Path {
				case efast + "file/predupload":
					check(t, input["slice_md5"] == fmt.Sprintf("%x", md5.Sum(content)), "bad probe hash")
					sendJSON(w, map[string]bool{"match": test.match})
				case efast + "file/dupload":
					attempts.Add(1)
					check(t, test.match && input["ondup"] == float64(2) && input["md5"] == fmt.Sprintf("%x", md5.Sum(content)) &&
						input["crc32"] == expectedCRC32, "bad instant upload digest: %v", input)
					if test.success {
						sendJSON(w, map[string]any{"success": true, "docid": "gns://file", "rev": "rx"})
					} else {
						sendJSON(w, map[string]bool{"success": false})
					}
				case efast + "file/osbeginupload":
					check(t, !test.success && input["docid"] == "gns://parent" && input["ondup"] == float64(2), "bad upload init: %v", input)
					sendJSON(w, map[string]any{"docid": "gns://file", "rev": "rx", "authrequest": []string{"POST", storage.URL, "key: folder:file", "x-as-userid: skip"}})
				case efast + "file/osendupload":
					commits.Add(1)
					check(t, input["docid"] == "gns://file" && input["rev"] == "rx", "bad commit: %v", input)
					check(t, input["md5"] == fmt.Sprintf("%x", md5.Sum(content)) &&
						input["slice_md5"] == input["md5"] && input["crc32"] == expectedCRC32, "missing commit checksums: %v", input)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected route %v", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer api.Close()
			out, err := testClient(api).Upload(t.Context(), bytes.NewReader(content),
				UploadOptions{ParentID: "parent", Name: "测试.txt", Size: int64(len(content)), ModTime: time.Unix(100, 0)})
			if err != nil || out.ID != "gns://file" || out.Revision != "rx" {
				t.Fatalf("upload = %+v, %v", out, err)
			}
			check(t, (attempts.Load() == 1 && test.match) || (attempts.Load() == 0 && !test.match), "unexpected instant upload attempts: %d", attempts.Load())
			check(t, (commits.Load() == 0 && test.success) || (commits.Load() == 1 && !test.success), "unexpected commit count: %d", commits.Load())
		})
	}
}

func TestMultipartRetryMergeAndCommit(t *testing.T) {
	const total = desktopPartSize + 1
	payload := make([]byte, total)
	payload[0], payload[total-1] = 'a', 'z'
	var events atomic.Int32
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/expired":
			w.WriteHeader(http.StatusForbidden)
		case "/1", "/2":
			var size int64 = desktopPartSize
			first := byte('a')
			if r.URL.Path == "/2" {
				size = 1
				first = 'z'
			}
			var head [1]byte
			_, readErr := io.ReadFull(r.Body, head[:])
			remaining, err := io.Copy(io.Discard, r.Body)
			check(t, r.Method == "PUT" && r.Header.Get("X-Signed") == "yes" && r.Header.Get("X-As-Userid") == "" &&
				r.ContentLength == size && remaining+1 == size && readErr == nil && err == nil && head[0] == first, "bad part %s", r.URL.Path)
			w.Header().Set("ETag", `"etag`+r.URL.Path+`"`)
			events.Add(1)
		case "/merge":
			content, err := io.ReadAll(r.Body)
			check(t, events.Load() == 2 && err == nil && string(content) == "<complete>\n\n</complete>" &&
				r.Header.Get("Content-Type") == "application/xml", "bad merge payload: %q", content)
			events.Add(1)
		default:
			t.Errorf("unexpected storage route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer storage.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input := requestJSON(t, r)
		switch r.URL.Path {
		case efast + "file/predupload":
			check(t, input["slice_md5"] == fmt.Sprintf("%x", md5.Sum(payload[:uploadProbeSize])), "wrong large-file slice")
			sendJSON(w, map[string]bool{"match": false})
		case efast + "file/osoption":
			sendJSON(w, partLimits{Min: 1 << 20, Max: 50 << 20, Count: 100})
		case efast + "file/osinitmultiupload":
			sendJSON(w, uploadTicket{ID: "id", Revision: "r", UploadID: "u"})
		case efast + "file/osuploadpart":
			part := func(path string) []string {
				return []string{"PUT", storage.URL + path, "X-Signed: yes", "x-as-userid: skip"}
			}
			requests := map[string][]string{}
			switch input["parts"] {
			case "1-2":
				requests["1"], requests["2"] = part("/expired"), part("/2")
			case "1-1":
				requests["1"] = part("/1")
			default:
				t.Errorf("unexpected part request %v", input)
			}
			sendJSON(w, map[string]any{"authrequests": requests})
		case efast + "file/oscompleteupload":
			partInfo, _ := input["partinfo"].(map[string]any)
			check(t, events.Load() == 2 && fmt.Sprint(partInfo["2"]) == `["etag/2" 1]`, "bad completion input: %v", input)
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "--boundary\r\n<complete>\n\n</complete>\r\n--boundary\r\n{\"authrequest\":[\"POST\",%q,\"Content-Type: application/xml\"]}\r\n--boundary--\r\n", storage.URL+"/merge")
		case efast + "file/osendupload":
			check(t, events.Load() == 3 && input["docid"] == "gns://id" && input["rev"] == "r", "commit happened before merge or used wrong ticket")
			check(t, input["slice_md5"] == fmt.Sprintf("%x", md5.Sum(payload[:uploadProbeSize])) &&
				input["md5"] == fmt.Sprintf("%x", md5.Sum(payload)) &&
				input["crc32"] == fmt.Sprintf("%08x", crc32.ChecksumIEEE(payload)), "missing multipart commit checksums: %v", input)
			events.Add(1)
			sendJSON(w, map[string]any{})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, err := testClient(api).Upload(ctx, bytes.NewReader(payload), UploadOptions{ParentID: "dest", Name: "big.bin", Size: total, ModTime: time.Now()})
	if err != nil || events.Load() != 4 {
		t.Fatalf("multipart upload: events=%d, err=%v", events.Load(), err)
	}
}

func TestCompletionWithMIMEHeaders(t *testing.T) {
	boundary := "xyz"
	data := strings.NewReader("--xyz\r\nContent-Type: application/xml\r\n\r\n<p/>\r\n--xyz\r\nContent-Type: application/json\r\n\r\n{\"authrequest\":[\"POST\",\"https://storage.example/merge\"]}\r\n--xyz--\r\n")
	raw, _ := io.ReadAll(data)
	body, signed, err := completionParts(raw, "multipart/mixed; boundary="+boundary)
	if err != nil || string(body) != "<p/>" || signed[0] != "POST" {
		t.Fatalf("completion: %q, %v", body, err)
	}
}
