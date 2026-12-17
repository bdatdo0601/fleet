package server

import (
	"cmp"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerAssistantSkillRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/skills", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		skills, err := v.ListSkills()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/skills/search", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query().Get("q")
		results, err := eng.SearchSkills(r.Context(), q, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"query": strings.TrimSpace(q), "results": results})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/skills/install", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Source    string `json:"source"`
			Skill     string `json:"skill"`
			Ref       string `json:"ref"`
			Slug      string `json:"slug"`
			Overwrite bool   `json:"overwrite"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		sk, bundle, err := eng.InstallSkill(r.Context(), req.Source, req.Skill, req.Ref, req.Slug, req.Overwrite)
		if err != nil {
			return err
		}
		eng.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]any{
			"skill":                  sk,
			"has_scripts":            bundle.HasScripts,
			"skipped_files":          bundle.SkippedFiles,
			"sync_to_fleet_stripped": bundle.SyncToFleetStripped,
		})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/skills/{name}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		sk, err := v.GetSkill(r.PathValue("name"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"skill": sk})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/skills/{name}/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		name := r.PathValue("name")
		relPath := r.URL.Query().Get("path")
		content, err := v.ReadSkillFile(name, relPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "path": cmp.Or(strings.TrimSpace(relPath), "SKILL.md"), "content": content})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/skills/{name}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		sk, err := v.SaveSkill(r.PathValue("name"), req.Content)
		if err != nil {
			return err
		}
		v.MaybeGitCommit(eng.Config().GitAutoCommit, "ui: save skill "+sk.Name)
		eng.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]any{"skill": sk})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/skills/{name}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		if err := v.DeleteSkill(r.PathValue("name")); err != nil {
			return err
		}
		v.MaybeGitCommit(eng.Config().GitAutoCommit, "ui: delete skill "+r.PathValue("name"))
		eng.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}

func registerAssistantVaultRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/vault/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rel := r.URL.Query().Get("path")
		v, mount, err := eng.ResolveVault(r.URL.Query().Get("vault"))
		if err != nil {
			return err
		}
		content, err := v.ReadFile(rel)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"vault": mount.Name, "path": rel, "content": content})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/vault/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Vault   string `json:"vault"`
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		v, mount, err := eng.ResolveVault(req.Vault)
		if err != nil {
			return err
		}
		if mount.ReadOnly {
			return &core.FleetError{Msg: fmt.Sprintf("vault %q is read-only", mount.Name), Status: http.StatusForbidden}
		}
		norm, err := v.WriteFile(req.Path, req.Content)
		if err != nil {
			return err
		}
		v.MaybeGitCommit(eng.Config().GitAutoCommit, "ui: update "+norm)
		writeJSON(w, http.StatusOK, map[string]string{"vault": mount.Name, "path": norm, "status": "saved"})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/vault/search", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		hits, err := eng.SearchVaults(r.URL.Query().Get("vault"), r.URL.Query().Get("q"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/vault/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		files, err := eng.ListVaultFiles(r.URL.Query().Get("vault"), r.URL.Query().Get("q"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/memory/observe", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel string `json:"channel"`
			Reflect bool   `json:"reflect"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Reflect {
			txt, err := eng.RunReflector(r.Context())
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, map[string]any{"reflected": true, "reflections": txt})
			return nil
		}
		res, err := eng.RunObserver(r.Context(), req.Channel)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	registerAssistantVaultGitRoutes(mux, eng, route)
}

func registerAssistantVaultGitRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/vault/history", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, mount, err := eng.ResolveVault(r.URL.Query().Get("vault"))
		if err != nil {
			return err
		}
		commits, err := v.GitHistory(queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"vault": mount.Name, "commits": commits})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/vault/diff", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, mount, err := eng.ResolveVault(r.URL.Query().Get("vault"))
		if err != nil {
			return err
		}
		sha := r.URL.Query().Get("sha")
		diff, err := v.GitDiff(sha)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"vault": mount.Name, "sha": sha, "diff": diff})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/vault/rollback", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Vault string `json:"vault"`
			SHA   string `json:"sha"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		v, mount, err := eng.ResolveVault(req.Vault)
		if err != nil {
			return err
		}
		if mount.ReadOnly {
			return &core.FleetError{Msg: fmt.Sprintf("vault %q is read-only", mount.Name), Status: http.StatusForbidden}
		}
		commit, err := v.GitRollback(req.SHA)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"vault": mount.Name, "commit": commit})
		return nil
	}))
}

func registerAssistantSandboxRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		maxMB := eng.ConfigView().Sandbox.MaxFileMB
		if maxMB <= 0 {
			maxMB = assistant.DefaultSandboxMaxFileMB
		}
		maxLimit := int64(maxMB+1) << 20
		r.Body = http.MaxBytesReader(w, r.Body, maxLimit)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return &core.FleetError{Msg: "invalid file upload: " + err.Error(), Status: http.StatusBadRequest}
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		ch := cmp.Or(strings.TrimSpace(r.FormValue("channel")), "general")
		topicID := strings.TrimSpace(r.FormValue("topic_id"))
		fh, header, err := r.FormFile("file")
		if err != nil {
			return &core.FleetError{Msg: "multipart field 'file' is required", Status: http.StatusBadRequest}
		}
		defer func() { _ = fh.Close() }()
		rec, err := eng.SaveUploadedFileWithTopic(ch, topicID, header.Filename, header.Header.Get("Content-Type"), fh)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"file": rec})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		files, err := eng.Store().ListChannelFiles(ch, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": ch, "files": files})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/files/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		f, fh, err := eng.OpenStoredFile(r.PathValue("id"))
		if err != nil {
			return err
		}
		defer func() { _ = fh.Close() }()
		w.Header().Set("Content-Type", cmp.Or(f.MimeType, "application/octet-stream"))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, no-store")
		disp := "attachment"
		if queryBool(r, "inline") && assistant.IsSafeInlinePreviewMIME(f.MimeType) {
			disp = "inline"
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": f.Name}))
		http.ServeContent(w, r, f.Name, time.Time{}, fh)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/sandbox/reset", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel     string `json:"channel"`
			ClearOutput bool   `json:"clear_output"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch := cmp.Or(strings.TrimSpace(req.Channel), "general")
		if err := eng.ResetSandbox(r.Context(), ch, req.ClearOutput); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": ch, "clear_output": req.ClearOutput})
		return nil
	}))
	registerAssistantSandboxWorkspaceRoutes(mux, eng, route)
}

func registerAssistantSandboxWorkspaceRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/sandbox/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		topicID := strings.TrimSpace(r.URL.Query().Get("topic_id"))
		listing, err := eng.ListSandboxWorkspace(ch, topicID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, listing)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/sandbox/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		relPath := r.URL.Query().Get("path")
		name, mimeType, fh, err := eng.OpenSandboxFile(ch, relPath)
		if err != nil {
			return err
		}
		defer func() { _ = fh.Close() }()
		w.Header().Set("Content-Type", cmp.Or(mimeType, "application/octet-stream"))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, no-store")
		disp := "attachment"
		if queryBool(r, "inline") && assistant.IsSafeInlinePreviewMIME(mimeType) {
			disp = "inline"
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": name}))
		http.ServeContent(w, r, name, time.Time{}, fh)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/sandbox/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		relPath := r.URL.Query().Get("path")
		if err := eng.DeleteSandboxFile(ch, relPath); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": ch, "path": relPath})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/sandbox/vault-import", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel   string `json:"channel"`
			TopicID   string `json:"topic_id"`
			Vault     string `json:"vault"`
			VaultPath string `json:"vault_path"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch := cmp.Or(strings.TrimSpace(req.Channel), "general")
		rec, err := eng.ImportVaultFileToSandbox(ch, req.TopicID, req.Vault, req.VaultPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"file": rec})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/sandbox/cleanup", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel       string `json:"channel"`
			Scope         string `json:"scope"`
			TopicID       string `json:"topic_id"`
			OlderThanDays int    `json:"older_than_days"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch := cmp.Or(strings.TrimSpace(req.Channel), "general")
		scope := cmp.Or(strings.TrimSpace(req.Scope), "stale")
		stats, err := eng.CleanupSandboxWorkspace(ch, scope, req.TopicID, req.OlderThanDays)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"channel":       ch,
			"scope":         scope,
			"removed_files": stats.RemovedFiles,
			"removed_bytes": stats.RemovedBytes,
			"removed_dirs":  stats.RemovedDirs,
		})
		return nil
	}))
}
