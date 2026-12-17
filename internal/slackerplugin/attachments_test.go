package slackerplugin

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestFileOnlySocketMessageKeepsReference(t *testing.T) {
	t.Parallel()
	var p eventsAPIPayload
	if err := json.Unmarshal([]byte(`{"event":{"type":"message","subtype":"file_share","channel":"C1","ts":"123.2","thread_ts":"123.1","user":"U1","files":[{"id":"F1","name":"failure.png","mimetype":"image/png","url_private":"https://files.slack.com/files-pri/secret"}]}}`), &p); err != nil {
		t.Fatal(err)
	}
	ev, ok := buildSlackSocketEvent(AccountMeta{ID: "work"}, ChannelMapping{}, true, p, nil, slackEventEnrichment{})
	b, _ := json.Marshal(ev)
	if !ok || ev.Subject != "slack:work:C1:123.1" || !strings.Contains(ev.Summary, "failure.png") || !strings.Contains(string(b), `"id":"F1"`) || bytes.Contains(b, []byte("secret")) {
		t.Fatalf("bad file event: %s", b)
	}
	if _, ok := buildSlackSocketEvent(AccountMeta{ID: "work"}, ChannelMapping{}, false, p, nil, slackEventEnrichment{}); ok {
		t.Fatal("file bypassed channel mapping")
	}
}

type screenshotTransport func(*http.Request) (*http.Response, error)

func (f screenshotTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestScreenshotDownloadBoundsAndRedirects(t *testing.T) {
	t.Parallel()
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c := SlackClient{HTTPClient: &http.Client{Transport: screenshotTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "files.slack.com" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("unexpected destination or token")
		}
		if strings.HasSuffix(r.URL.Path, "redirect") {
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://example.com/other"}}, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(img.Bytes()))}, nil
	})}}
	f := slackFile{MIME: "image/png", PrivateURL: "https://files.slack.com/files-pri/F1"}
	if !bytes.Equal(c.downloadScreenshot(t.Context(), "test", f), img.Bytes()) {
		t.Fatal("valid screenshot missing")
	}
	f.Size = 5 << 20
	if c.downloadScreenshot(t.Context(), "test", f) != nil {
		t.Error("accepted oversized file")
	}
	f.Size = 0
	for _, url := range []string{"https://other.example/files-pri/F1", "http://files.slack.com/files-pri/F1", "https://files.slack.com/files-pri/redirect"} {
		f.PrivateURL = url
		if c.downloadScreenshot(t.Context(), "test", f) != nil {
			t.Errorf("accepted %s", url)
		}
	}
	if calls != 2 {
		t.Fatalf("made %d requests", calls)
	}
	if _, err := new(PluginServer).mcpReadMessages(t.Context(), mcpCaller{}, map[string]any{"channel": "C1", "extract_ts": "1.2"}); err == nil {
		t.Error("non-admin screenshot read")
	}
}
