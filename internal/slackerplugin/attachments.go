package slackerplugin

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg" // Register JPEG headers for image.DecodeConfig.
	_ "image/png"  // Register PNG headers for image.DecodeConfig.
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// The private download URL stays inside the Slack API client.
type slackFile struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	MIME       string `json:"mimetype"`
	Size       int64  `json:"size"`
	PrivateURL string `json:"url_private"`
}

type fileReference struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mimetype"`
	Text string `json:"ocr_text,omitempty"`
}

func fileReferences(files []slackFile) []fileReference {
	var out []fileReference
	for _, f := range files {
		if f.ID == "" || len(f.ID) > 80 {
			continue
		}
		out = append(out, fileReference{ID: f.ID, Name: truncateSlackSummary(f.Name, 120), MIME: truncateSlackSummary(f.MIME, 80)})
		if len(out) == 4 {
			break
		}
	}
	return out
}

func (c *SlackClient) extractScreenshot(ctx context.Context, token string, files []slackFile, refs []fileReference) {
	for i, ref := range refs {
		if ref.MIME != "image/png" && ref.MIME != "image/jpeg" {
			continue
		}
		for _, f := range files {
			if f.ID != ref.ID {
				continue
			}
			ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			if data := c.downloadScreenshot(ctx, token, f); len(data) > 0 {
				refs[i].Text = truncateSlackSummary(recognizeText(ctx, data), 800)
			}
			return
		}
	}
}

func (c *SlackClient) downloadScreenshot(ctx context.Context, token string, f slackFile) []byte {
	const maxSize = 4 << 20
	u, err := url.Parse(f.PrivateURL)
	if err != nil || u.Scheme != "https" || u.Host != "files.slack.com" || u.User != nil || !strings.HasPrefix(u.Path, "/files-pri/") || token == "" || f.Size > maxSize {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Transport: c.httpClient().Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || len(data) > maxSize {
		return nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != f.MIME || int64(cfg.Width)*int64(cfg.Height) > 12_000_000 {
		return nil
	}
	return data
}

// Use native Vision on the Mac listener. No image bytes go to a model provider.
const visionOCR = `
ObjC.import("Vision")
ObjC.import("Foundation")
const data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile
const handler = $.VNImageRequestHandler.alloc.initWithDataOptions(data, $({}))
const request = $.VNRecognizeTextRequest.alloc.init
request.recognitionLevel = 0
handler.performRequestsError($.NSArray.arrayWithObject(request), null)
let lines = []
for (let i = 0; i < request.results.count && i < 60; i++) {
 const options = request.results.objectAtIndex(i).topCandidates(1)
 if (options.count) lines.push(ObjC.unwrap(options.objectAtIndex(0).string))
}
lines.join("\n")
`

func recognizeText(ctx context.Context, data []byte) string {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", visionOCR)
	} else {
		cmd = exec.CommandContext(ctx, "tesseract", "stdin", "stdout")
	}
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
