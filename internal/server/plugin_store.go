package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type cachedPluginStore struct {
	version string
	dir     string
	store   *plugins.PluginStore
}

type pluginStoreManager struct {
	fleet  *core.Fleet
	mu     sync.Mutex
	stores map[string]cachedPluginStore
}

func newPluginStoreManager(fleet *core.Fleet) *pluginStoreManager {
	return &pluginStoreManager{
		fleet:  fleet,
		stores: make(map[string]cachedPluginStore),
	}
}

func (m *pluginStoreManager) open(pluginName string) (*plugins.PluginStore, plugins.InstalledPlugin, error) {
	inst, err := plugins.LoadOne(m.fleet.Root, pluginName)
	if err != nil {
		if strings.Contains(err.Error(), "invalid plugin name") {
			return nil, plugins.InstalledPlugin{}, &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		if strings.Contains(err.Error(), "is not installed") {
			return nil, plugins.InstalledPlugin{}, &core.FleetError{Msg: err.Error(), Status: http.StatusNotFound}
		}
		return nil, plugins.InstalledPlugin{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if existing, ok := m.stores[inst.Manifest.Name]; ok {
		if existing.version == inst.Manifest.Version && existing.dir == inst.Dir {
			return existing.store, inst, nil
		}
		_ = existing.store.Close()
		delete(m.stores, inst.Manifest.Name)
	}

	st, err := plugins.OpenPluginStore(m.fleet.Root, inst)
	if err != nil {
		return nil, plugins.InstalledPlugin{}, err
	}
	m.stores[inst.Manifest.Name] = cachedPluginStore{
		version: inst.Manifest.Version,
		dir:     inst.Dir,
		store:   st,
	}
	return st, inst, nil
}

func (m *pluginStoreManager) close(pluginName string) {
	clean := strings.ToLower(strings.TrimSpace(pluginName))
	if clean == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.stores[clean]; ok {
		_ = existing.store.Close()
		delete(m.stores, clean)
	}
}

func (m *pluginStoreManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.stores {
		if existing.store != nil {
			_ = existing.store.Close()
		}
	}
	clear(m.stores)
}

func mapPluginStoreErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, plugins.ErrCollectionNotFound) || errors.Is(err, plugins.ErrRecordNotFound) {
		return &core.FleetError{Msg: err.Error(), Status: http.StatusNotFound}
	}
	if errors.Is(err, plugins.ErrSchemaValidation) {
		return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	msg := err.Error()
	if strings.Contains(msg, "invalid record id") || strings.Contains(msg, "filter") {
		return &core.FleetError{Msg: msg, Status: http.StatusBadRequest}
	}
	return err
}

func shouldEmitPluginStoreEvent(inst plugins.InstalledPlugin, collection string) bool {
	if inst.Manifest.Storage == nil {
		return false
	}
	spec, ok := inst.Manifest.Storage.Collections[strings.ToLower(strings.TrimSpace(collection))]
	if !ok {
		return false
	}
	return spec.ShouldEmitEvents()
}

func publishPluginStoreEvent(fleet *core.Fleet, inst plugins.InstalledPlugin, collection, id, action string, data map[string]any) {
	if fleet.Events == nil {
		return
	}
	prefix := "plugin." + inst.Manifest.Name
	if inst.Manifest.Events != nil && strings.TrimSpace(inst.Manifest.Events.EmitsPrefix) != "" {
		prefix = strings.TrimRight(strings.TrimSpace(inst.Manifest.Events.EmitsPrefix), ".")
	}
	bucket := time.Now().UTC().Unix() / 60
	dedupeKey := fmt.Sprintf("plugin-store:%s:%s:%s:%s:%d", inst.Manifest.Name, collection, id, action, bucket)
	if data != nil {
		if raw, err := json.Marshal(data); err == nil {
			sum := sha256.Sum256(raw)
			dedupeKey = fmt.Sprintf(
				"plugin-store:%s:%s:%s:%s:%s:%d",
				inst.Manifest.Name, collection, id, action, hex.EncodeToString(sum[:])[:16], bucket,
			)
		}
	}
	_, _, _ = fleet.Events.Publish(events.Event{
		Type:      prefix + ".store." + action,
		Severity:  "info",
		Source:    "plugin:" + inst.Manifest.Name,
		Subject:   collection + "/" + id,
		DedupeKey: dedupeKey,
		Title:     fmt.Sprintf("%s %s/%s %s", inst.Manifest.Name, collection, id, action),
		Payload: map[string]any{
			"plugin":     inst.Manifest.Name,
			"collection": collection,
			"id":         id,
			"action":     action,
		},
	})
}

func registerPluginStoreRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	mgr *pluginStoreManager,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	if mgr == nil {
		mgr = newPluginStoreManager(fleet)
	}
	mux.HandleFunc("GET /v1/plugins/{name}/store/collections", route(true, handlePluginStoreCollections(mgr)))
	mux.HandleFunc("GET /v1/plugins/{name}/store/search", route(true, handlePluginStoreSearch(mgr)))
	mux.HandleFunc("GET /v1/plugins/{name}/store/{collection}", route(true, handlePluginStoreList(mgr)))
	mux.HandleFunc("GET /v1/plugins/{name}/store/{collection}/{id}", route(true, handlePluginStoreGet(mgr)))
	mux.HandleFunc("PUT /v1/plugins/{name}/store/{collection}/{id}", route(true, handlePluginStoreUpsert(fleet, mgr)))
	mux.HandleFunc("DELETE /v1/plugins/{name}/store/{collection}/{id}", route(true, handlePluginStoreDelete(fleet, mgr)))
}

func handlePluginStoreCollections(mgr *pluginStoreManager) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, inst, err := mgr.open(r.PathValue("name"))
		if err != nil {
			return err
		}
		cols, err := st.Collections()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"plugin":      inst.Manifest.Name,
			"collections": cols,
		})
		return nil
	}
}

func handlePluginStoreSearch(mgr *pluginStoreManager) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, _, err := mgr.open(r.PathValue("name"))
		if err != nil {
			return err
		}
		q := r.URL.Query()
		hits, err := st.Search(plugins.SearchOptions{
			Collection: strings.TrimSpace(q.Get("collection")),
			Query:      q.Get("q"),
			Limit:      queryInt(r, "limit"),
		})
		if err != nil {
			return mapPluginStoreErr(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"records": hits})
		return nil
	}
}

func handlePluginStoreList(mgr *pluginStoreManager) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, _, err := mgr.open(r.PathValue("name"))
		if err != nil {
			return err
		}
		q := r.URL.Query()
		filters := make(map[string]string)
		for k, vals := range q {
			if field, ok := strings.CutPrefix(k, "filter."); ok && field != "" && len(vals) > 0 {
				filters[field] = vals[0]
			}
		}
		records, err := st.List(r.PathValue("collection"), plugins.ListOptions{
			Filters: filters,
			Limit:   queryInt(r, "limit"),
			Offset:  queryInt(r, "offset"),
		})
		if err != nil {
			return mapPluginStoreErr(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"records": records})
		return nil
	}
}

func handlePluginStoreGet(mgr *pluginStoreManager) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, _, err := mgr.open(r.PathValue("name"))
		if err != nil {
			return err
		}
		rec, err := st.Get(r.PathValue("collection"), r.PathValue("id"))
		if err != nil {
			return mapPluginStoreErr(err)
		}
		writeJSON(w, http.StatusOK, rec)
		return nil
	}
}

func recordPluginStoreOp(fleet *core.Fleet, ev observability.PluginStoreOpEvent) {
	if fleet == nil {
		return
	}
	observability.DefaultHose(fleet.Root).RecordPluginStoreOp(ev)
}

func handlePluginStoreUpsert(fleet *core.Fleet, mgr *pluginStoreManager) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, inst, err := mgr.open(r.PathValue("name"))
		if err != nil {
			return err
		}
		var data map[string]any
		if err := readJSONBody(w, r, &data); err != nil {
			return err
		}
		if data == nil {
			return &core.FleetError{Msg: "request body must be a JSON object", Status: http.StatusBadRequest}
		}
		collection := r.PathValue("collection")
		id := r.PathValue("id")
		start := time.Now()
		rec, changed, err := st.Upsert(collection, id, data)
		if err != nil {
			recordPluginStoreOp(fleet, observability.PluginStoreOpEvent{
				Plugin:     inst.Manifest.Name,
				Collection: strings.ToLower(strings.TrimSpace(collection)),
				RecordID:   strings.TrimSpace(id),
				Action:     "upserted",
				Changed:    false,
				Duration:   time.Since(start),
				Err:        err.Error(),
			})
			return mapPluginStoreErr(err)
		}
		recordPluginStoreOp(fleet, observability.PluginStoreOpEvent{
			Plugin:     inst.Manifest.Name,
			Collection: rec.Collection,
			RecordID:   rec.ID,
			Action:     "upserted",
			Changed:    changed,
			Duration:   time.Since(start),
		})
		if changed && shouldEmitPluginStoreEvent(inst, rec.Collection) {
			publishPluginStoreEvent(fleet, inst, rec.Collection, rec.ID, "upserted", rec.Data)
		}
		writeJSON(w, http.StatusOK, rec)
		return nil
	}
}

func handlePluginStoreDelete(fleet *core.Fleet, mgr *pluginStoreManager) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, inst, err := mgr.open(r.PathValue("name"))
		if err != nil {
			return err
		}
		collection := r.PathValue("collection")
		id := r.PathValue("id")
		colName := strings.ToLower(strings.TrimSpace(collection))
		cleanID := strings.TrimSpace(id)
		start := time.Now()
		if err := st.Delete(collection, id); err != nil {
			recordPluginStoreOp(fleet, observability.PluginStoreOpEvent{
				Plugin:     inst.Manifest.Name,
				Collection: colName,
				RecordID:   cleanID,
				Action:     "deleted",
				Changed:    false,
				Duration:   time.Since(start),
				Err:        err.Error(),
			})
			return mapPluginStoreErr(err)
		}
		recordPluginStoreOp(fleet, observability.PluginStoreOpEvent{
			Plugin:     inst.Manifest.Name,
			Collection: colName,
			RecordID:   cleanID,
			Action:     "deleted",
			Changed:    true,
			Duration:   time.Since(start),
		})
		if shouldEmitPluginStoreEvent(inst, colName) {
			publishPluginStoreEvent(fleet, inst, colName, cleanID, "deleted", nil)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted":    true,
			"collection": colName,
			"id":         cleanID,
		})
		return nil
	}
}
