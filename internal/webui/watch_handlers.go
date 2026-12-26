package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

var errWatchNotFound = errors.New("no watch has that name")

// applyWatches edits the watch list, applies it live and saves it. change works on a private
// copy. Nothing is kept unless every step succeeds; on failure the error is already written.
func (s *Server) applyWatches(
	w http.ResponseWriter,
	change func([]config.WatchConfig) ([]config.WatchConfig, error),
) (*config.Config, bool) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.cfgMu.RLock()
	prevCfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	fail := func(status int, err error) (*config.Config, bool) {
		writeJSONError(w, status, err.Error())
		return nil, false
	}

	nextCfg := prevCfg.Clone()
	watches, err := change(nextCfg.Watches)
	if errors.Is(err, errWatchNotFound) {
		return fail(http.StatusNotFound, err)
	}
	if err != nil {
		return fail(http.StatusBadRequest, err)
	}
	nextCfg.Watches = watches
	nextCfg.ApplyDefaults()
	if err := nextCfg.Validate(); err != nil {
		return fail(http.StatusBadRequest, err)
	}
	for _, watch := range nextCfg.Watches {
		if _, err := vinted.LookupMarket(watch.Market); err != nil {
			return fail(http.StatusBadRequest, fmt.Errorf("watch %q: %w", watch.Name, err))
		}
	}
	if _, err := monitor.BuildFeeds(nextCfg.Watches); err != nil {
		return fail(http.StatusBadRequest, err)
	}

	if s.runner != nil {
		if err := s.runner.ReloadWatches(nextCfg.Watches); err != nil {
			return fail(http.StatusBadRequest, err)
		}
	}
	if s.configPath != "" {
		if err := saveConfigAtomic(s.configPath, nextCfg); err != nil {
			if s.runner != nil {
				if rbErr := s.runner.ReloadWatches(prevCfg.Watches); rbErr != nil {
					s.logger.Error("failed to roll back watches after persistence error", "error", rbErr)
				}
			}
			return fail(http.StatusInternalServerError, fmt.Errorf("persist config: %w", err))
		}
	}

	s.cfgMu.Lock()
	s.cfg = nextCfg
	s.cfgMu.Unlock()
	return nextCfg, true
}

// handlePutWatches replaces the whole watch list.
func (s *Server) handlePutWatches(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Watches []config.WatchConfig `json:"watches"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	cfg, ok := s.applyWatches(w, func([]config.WatchConfig) ([]config.WatchConfig, error) {
		return req.Watches, nil
	})
	if ok {
		writeJSON(w, http.StatusOK, buildSanitizedConfig(cfg))
	}
}

// handleSaveWatch creates one watch, or changes the one with the same name. Fields that are
// left out keep their value, and null clears a field.
func (s *Server) handleSaveWatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Watch map[string]json.RawMessage `json:"watch"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	var name string
	if err := json.Unmarshal(req.Watch["name"], &name); err != nil || strings.TrimSpace(name) == "" {
		writeJSONError(w, http.StatusBadRequest, "watch.name is required")
		return
	}
	name = strings.TrimSpace(name)
	index, created := 0, false
	cfg, ok := s.applyWatches(w, func(watches []config.WatchConfig) ([]config.WatchConfig, error) {
		index = slices.IndexFunc(watches, func(w config.WatchConfig) bool { return w.Name == name })
		created = index < 0
		if created {
			index = len(watches)
			watches = append(watches, config.WatchConfig{Name: name})
		}
		updated, err := mergeWatch(watches[index], req.Watch)
		if err != nil {
			return nil, err
		}
		updated.Name = name
		watches[index] = updated
		return watches, nil
	})
	if !ok {
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"created": created, "watch": sanitizeWatch(cfg.Watches[index])})
}

// mergeWatch overlays the given JSON fields on a watch.
func mergeWatch(base config.WatchConfig, fields map[string]json.RawMessage) (config.WatchConfig, error) {
	raw, err := json.Marshal(base)
	if err != nil {
		return base, err
	}
	merged := make(map[string]json.RawMessage)
	if err := json.Unmarshal(raw, &merged); err != nil {
		return base, err
	}
	for field, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			delete(merged, field)
			continue
		}
		merged[field] = value
	}
	if raw, err = json.Marshal(merged); err != nil {
		return base, err
	}
	// A misspelt field would otherwise be dropped without a word.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var out config.WatchConfig
	if err := dec.Decode(&out); err != nil {
		return base, fmt.Errorf("invalid watch: %w", err)
	}
	return out, nil
}

// handleDeleteWatch removes one watch by name.
func (s *Server) handleDeleteWatch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	_, ok := s.applyWatches(w, func(watches []config.WatchConfig) ([]config.WatchConfig, error) {
		index := slices.IndexFunc(watches, func(w config.WatchConfig) bool { return w.Name == name })
		if index < 0 {
			return nil, fmt.Errorf("%w: %q", errWatchNotFound, name)
		}
		return slices.Delete(watches, index, index+1), nil
	})
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": name})
	}
}
