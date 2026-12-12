package fakeplane

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// getMP4RecordFile 与 downloadFile 的请求连同 API 密钥一起入记录，但交回去的
// 字节与 JSON 不再含该密钥。
// getMP4RecordFile and downloadFile are recorded, including the API secret.
// The bytes and JSON handed back do not repeat that secret.
func TestListAndDownloadRecordSecret(t *testing.T) {
	const secret = "test-secret"
	fake := New(t)

	listURL := fake.URL() + "/index/api/getMP4RecordFile?secret=" + secret +
		"&vhost=__defaultVhost__&app=room-a&stream=bob"
	listResp, err := http.Get(listURL)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	defer listResp.Body.Close()
	listBody, _ := io.ReadAll(listResp.Body)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d, body %s", listResp.StatusCode, listBody)
	}
	if strings.Contains(string(listBody), secret) {
		t.Fatalf("list response contains the secret: %s", listBody)
	}
	lists := Filter(fake.Requests(), "GET", "/index/api/getMP4RecordFile")
	if len(lists) != 1 {
		t.Fatalf("recorded list calls = %d, want 1: %+v", len(lists), fake.Requests())
	}
	if lists[0].Query.Get("secret") != secret {
		t.Fatalf("list secret = %q, want %s", lists[0].Query.Get("secret"), secret)
	}

	filePath := "/data/mp4/room-a/bob/2020-02-01/12-00-00-0.mp4"
	dlQuery := url.Values{}
	dlQuery.Set("secret", secret)
	dlQuery.Set("file_path", filePath)
	dlURL := fake.URL() + "/index/api/downloadFile?" + dlQuery.Encode()
	dlResp, err := http.Get(dlURL)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer dlResp.Body.Close()
	payload, _ := io.ReadAll(dlResp.Body)
	if dlResp.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d, body %s", dlResp.StatusCode, payload)
	}
	if len(payload) == 0 {
		t.Fatal("download body is empty")
	}
	if strings.Contains(string(payload), secret) || strings.Contains(string(payload), "downloadRoot") {
		t.Fatalf("download response contains media-plane secrets: %q", payload)
	}
	downloads := Filter(fake.Requests(), "GET", "/index/api/downloadFile")
	if len(downloads) != 1 {
		t.Fatalf("recorded download calls = %d, want 1", len(downloads))
	}
	if downloads[0].Query.Get("secret") != secret {
		t.Fatalf("download secret = %q, want %s", downloads[0].Query.Get("secret"), secret)
	}
	if downloads[0].Query.Get("file_path") != filePath {
		t.Fatalf("file_path = %q, want %q", downloads[0].Query.Get("file_path"), filePath)
	}
}
