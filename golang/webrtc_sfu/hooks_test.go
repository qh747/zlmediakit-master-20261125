package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The five media-plane hook endpoints (ticket 05). Every one of them answers
// in the shape the media plane's response parser demands: HTTP 200 with a JSON
// body carrying an integer code, and code zero whenever nothing is being
// rejected. A business rejection travels in the err field (on_sfu_bind) or a
// non-zero integer code plus err (on_publish, whose hook handler only honours
// the outer code); neither shape is ever a retry-triggering envelope.

// hookPaths lists the five endpoints on the path the media plane is
// configured with.
var hookPaths = []string{
	"/hook/on_publish",
	"/hook/on_stream_changed",
	"/hook/on_sfu_bind",
	"/hook/on_server_started",
	"/hook/on_server_keepalive",
}

// postHook posts one body to a hook endpoint and returns the parsed JSON
// fields. The status must be 200: anything else would be a retry-triggering
// envelope.
func postHook(t *testing.T, ts *httptest.Server, path, body string) map[string]json.RawMessage {
	t.Helper()
	resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = HTTP %d %s, want 200", path, resp.StatusCode, raw)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("POST %s body %s is not a JSON object: %v", path, raw, err)
	}
	return fields
}

// hookCode extracts the envelope code. It must be a JSON integer (the media
// plane's parser rejects anything else and retries forever).
func hookCode(t *testing.T, fields map[string]json.RawMessage) int64 {
	t.Helper()
	raw, ok := fields["code"]
	if !ok {
		t.Fatalf("hook response %v has no code field", fields)
	}
	var code int64
	if err := json.Unmarshal(raw, &code); err != nil {
		t.Fatalf("hook response code %s is not an integer: %v", raw, err)
	}
	return code
}

// hookErr extracts the business-rejection field, empty when absent.
func hookErr(fields map[string]json.RawMessage) string {
	raw, ok := fields["err"]
	if !ok {
		return ""
	}
	var s string
	json.Unmarshal(raw, &s)
	return s
}

// TestHookEndpointsAnswerCodeZeroOnUnexpectedBodies: an unexpected body shape
// is answered with code zero rather than an error, so the media plane does not
// retry. The code must be a JSON integer on every endpoint, whatever the body.
func TestHookEndpointsAnswerCodeZeroOnUnexpectedBodies(t *testing.T) {
	ts := newTestServer(t, nil)

	bodies := []string{
		`{not json`,
		``,
		`[]`,
		`123`,
		`"str"`,
		`{}`,
		`{"regist":"yes","app":"a","stream":"b"}`, // regist must be a bool
		`{"app":"room-a"}`,                        // no stream: unexpected shape
	}
	for _, path := range hookPaths {
		for _, body := range bodies {
			fields := postHook(t, ts, path, body)
			if code := hookCode(t, fields); code != 0 {
				t.Errorf("POST %s body %q: code = %d, want 0", path, body, code)
			}
		}
	}
}
