package node

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

func writeBrowserJSON(w http.ResponseWriter, statusCode int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *Daemon) handleLocalBrowserStatus(w http.ResponseWriter, r *http.Request) {
	writeBrowserJSON(w, http.StatusOK, d.browserManager().Status(r.Context()))
}

func (d *Daemon) handleLocalBrowserEnsure(w http.ResponseWriter, r *http.Request) {
	var req BrowserEnsureRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil {
			writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
				writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
				return
			}
		}
	}
	st, err := d.browserManager().Ensure(r.Context(), req)
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (d *Daemon) handleLocalBrowserStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disable *bool `json:"disable"`
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			_ = json.Unmarshal([]byte(trimmed), &req)
		}
	}
	disable := true
	if req.Disable != nil {
		disable = *req.Disable
	}
	st, err := d.browserManager().Stop(r.Context(), disable)
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (d *Daemon) handleLocalBrowserRestart(w http.ResponseWriter, r *http.Request) {
	st, err := d.browserManager().Restart(r.Context())
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (d *Daemon) handleLocalBrowserOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err != nil {
			writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
			if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
				writeBrowserJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
				return
			}
		}
	}
	res, err := d.browserManager().OpenTab(r.Context(), req.URL)
	if err != nil {
		writeBrowserJSON(w, http.StatusOK, map[string]any{"status": res.Status, "target_id": res.TargetID, "url": res.URL, "error": err.Error()})
		return
	}
	writeBrowserJSON(w, http.StatusOK, res)
}
