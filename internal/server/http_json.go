package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/core"
)

const gzipJSONMinBytes = 4096

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, hdr := range r.Header.Values("Accept-Encoding") {
		for part := range strings.SplitSeq(hdr, ",") {
			name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			disabled := false
			for param := range strings.SplitSeq(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
						disabled = true
					}
				}
			}
			if !disabled {
				return true
			}
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	writeJSONForRequest(w, nil, status, payload)
}

func writeJSONForRequest(w http.ResponseWriter, r *http.Request, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"error":"internal encode error"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r != nil {
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if len(data) >= gzipJSONMinBytes && acceptsGzip(r) {
		var buf bytes.Buffer
		if gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed); err == nil {
			if _, wErr := gz.Write(data); wErr == nil && gz.Close() == nil && buf.Len() < len(data) {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
				w.WriteHeader(status)
				_, _ = w.Write(buf.Bytes())
				return
			}
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	return readJSONBodyLimit(w, r, dst, MaxBody)
}

func readJSONBodyLimit(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			return &core.FleetError{Msg: "Content-Type must be application/json", Status: http.StatusUnsupportedMediaType}
		}
	}
	if r.ContentLength > maxBytes {
		return &core.FleetError{Msg: "request too large", Status: http.StatusRequestEntityTooLarge}
	}
	var data []byte
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
		var err error
		data, err = io.ReadAll(r.Body)
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				return &core.FleetError{Msg: "request too large", Status: http.StatusRequestEntityTooLarge}
			}
			return &core.FleetError{Msg: "failed to read body", Status: http.StatusBadRequest}
		}
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		data = []byte("{}")
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return &core.FleetError{Msg: "invalid JSON", Status: http.StatusBadRequest}
	}
	return nil
}
