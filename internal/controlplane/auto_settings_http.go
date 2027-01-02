package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/tickets"
)

const maxAutoModelBytes = 200

// AutoHarnessOption is one entry in the Harness dropdown on Settings → Auto modes.
type AutoHarnessOption struct {
	Value     string `json:"value"`
	Label     string `json:"label"`
	Harness   string `json:"harness"`
	Transport string `json:"transport,omitempty"`
}

// AutoEffortOption is one entry in the Effort dropdown on Settings → Auto modes.
type AutoEffortOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// AutoSettingsOptions lists the dropdown choices exposed by GET /api/v1/settings/auto.
type AutoSettingsOptions struct {
	Harnesses []AutoHarnessOption `json:"harnesses"`
	Models    map[string][]string `json:"models"`
	Efforts   []AutoEffortOption  `json:"efforts"`
}

// AutoStageView is one stage inside an Auto mode, with factory defaults and
// effective values after DB overrides.
type AutoStageView struct {
	Stage            string     `json:"stage"`
	Role             string     `json:"role,omitempty"`
	AgentName        string     `json:"agent_name"`
	DefaultHarness   string     `json:"default_harness"`
	DefaultTransport string     `json:"default_transport,omitempty"`
	DefaultModel     string     `json:"default_model,omitempty"`
	DefaultEffort    string     `json:"default_effort,omitempty"`
	DefaultCommand   string     `json:"default_command,omitempty"`
	Harness          string     `json:"harness"`
	Transport        string     `json:"transport,omitempty"`
	Model            string     `json:"model,omitempty"`
	Effort           string     `json:"effort,omitempty"`
	Provider         string     `json:"provider,omitempty"`
	Overridden       bool       `json:"overridden"`
	HasMaxTokens     bool       `json:"has_max_tokens,omitempty"`
	CodexSandbox     bool       `json:"codex_sandbox,omitempty"`
	UpdatedBy        string     `json:"updated_by,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
}

// AutoModeView is the Auto triage router or one of its route_targets execution modes.
type AutoModeView struct {
	Mode        string          `json:"mode"`
	Kind        string          `json:"kind"`
	Description string          `json:"description,omitempty"`
	Overridden  bool            `json:"overridden"`
	Stages      []AutoStageView `json:"stages"`
}

// AutoSettingsView is the response body for GET/PUT/DELETE /api/v1/settings/auto.
type AutoSettingsView struct {
	Enabled  bool                  `json:"enabled"`
	Router   string                `json:"router,omitempty"`
	Modes    []AutoModeView        `json:"modes"`
	Options  AutoSettingsOptions   `json:"options"`
	Warnings []factory.AutoWarning `json:"warnings"`
}

type autoOverrideInput struct {
	Mode      string `json:"mode"`
	Stage     string `json:"stage"`
	Harness   string `json:"harness"`
	Transport string `json:"transport"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
}

func curatedAutoModels() map[string][]string {
	return map[string][]string{
		"claude": {"haiku", "sonnet", "opus", "fable"},
		"agy":    {"gemini-helium-high", "gemini-4-neon-high", "gemini-4-neon-medium", "gemini-4-neon-low", "gemini-4-hydrogen-high"},
		"omp":    {"openai-codex/gpt-6-luna", "openai-codex/gpt-6.1-terra", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6.3-astra", "xai/grok-4.7", "dsh/dsh-harness"},
		"codex":  {"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"},
		"pi":     {"openai-codex/gpt-6-luna", "openai-codex/gpt-6.1-terra", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6.3-astra", "xai/grok-4.7"},
	}
}

func autoSettingsOptions(loaded *factory.Factory, saved []tickets.AutoStageOverride) AutoSettingsOptions {
	harnesses := []AutoHarnessOption{
		{Value: "claude:vm", Label: "Claude Code (VM)", Harness: "claude", Transport: harness.TransportVM},
		{Value: "claude:local", Label: "Claude Code (Local)", Harness: "claude", Transport: harness.TransportLocal},
		{Value: "agy", Label: "Antigravity (agy)", Harness: "agy"},
		{Value: "omp", Label: "Oh My Pi (omp)", Harness: "omp"},
		{Value: "codex", Label: "Codex (codex)", Harness: "codex"},
		{Value: "pi", Label: "Pi (pi)", Harness: "pi"},
	}
	models := curatedAutoModels()
	addModel := func(h, m string) {
		m = strings.TrimSpace(m)
		if h == "" || m == "" {
			return
		}
		if !slices.Contains(models[h], m) {
			models[h] = append(models[h], m)
		}
	}
	if loaded != nil {
		for _, a := range loaded.Agents {
			addModel(a.Harness, a.Model)
		}
	}
	for _, ov := range saved {
		addModel(ov.Harness, ov.Model)
	}
	efforts := []AutoEffortOption{
		{Value: "", Label: "Default"},
		{Value: "low", Label: "Low"},
		{Value: "medium", Label: "Medium"},
		{Value: "high", Label: "High"},
		{Value: "max", Label: "Max"},
	}
	return AutoSettingsOptions{
		Harnesses: harnesses,
		Models:    models,
		Efforts:   efforts,
	}
}

func validateAutoModel(model string) error {
	if model == "" {
		return nil
	}
	if len(model) > maxAutoModelBytes {
		return fmt.Errorf("model must be at most %d bytes", maxAutoModelBytes)
	}
	if !utf8.ValidString(model) {
		return errors.New("model must be valid UTF-8")
	}
	if strings.HasPrefix(model, "-") {
		return fmt.Errorf("model %q must not start with '-'", model)
	}
	for _, r := range model {
		if r < 0x20 || r == 0x7f {
			return errors.New("model must not contain control characters")
		}
	}
	return nil
}

func (s *Server) buildAutoSettingsView(ctx context.Context, st serverState) (AutoSettingsView, error) {
	routerName, modes := st.factory.AutoModes()
	var saved []tickets.AutoStageOverride
	if s.store != nil {
		var err error
		saved, err = s.store.AutoStageOverrides(ctx)
		if err != nil {
			return AutoSettingsView{}, err
		}
	}
	view := AutoSettingsView{
		Enabled:  routerName != "",
		Router:   routerName,
		Modes:    make([]AutoModeView, 0, len(modes)),
		Options:  autoSettingsOptions(st.factory, saved),
		Warnings: []factory.AutoWarning{},
	}
	savedByKey := make(map[string]tickets.AutoStageOverride, len(saved))
	factoryOverrides := make(map[string]factory.AutoStageOverride, len(saved))
	for _, ov := range saved {
		key := ov.Mode + "\x00" + ov.Stage
		savedByKey[key] = ov
		factoryOverrides[key] = factory.AutoStageOverride{
			Mode:      ov.Mode,
			Stage:     ov.Stage,
			Harness:   ov.Harness,
			Transport: ov.Transport,
			Model:     ov.Model,
			Effort:    ov.Effort,
		}
	}
	for _, mode := range modes {
		mv := AutoModeView{
			Mode:        mode.Mode,
			Kind:        mode.Kind,
			Description: mode.Description,
			Stages:      make([]AutoStageView, 0, len(mode.Stages)),
		}
		for _, stage := range mode.Stages {
			sv := AutoStageView{
				Stage:            stage.Stage,
				Role:             stage.Role,
				AgentName:        stage.AgentName,
				DefaultHarness:   stage.DefaultHarness,
				DefaultTransport: stage.DefaultTransport,
				DefaultModel:     stage.DefaultModel,
				DefaultEffort:    stage.DefaultEffort,
				DefaultCommand:   stage.DefaultCommand,
				Harness:          stage.DefaultHarness,
				Transport:        stage.DefaultTransport,
				Model:            stage.DefaultModel,
				Effort:           stage.DefaultEffort,
				HasMaxTokens:     stage.HasMaxTokens,
				CodexSandbox:     stage.CodexSandbox,
			}
			effCmd := stage.DefaultCommand
			if ov, ok := savedByKey[mode.Mode+"\x00"+stage.Stage]; ok {
				sv.Overridden = true
				mv.Overridden = true
				if ov.Harness != "" && ov.Harness != sv.Harness {
					sv.Harness = ov.Harness
					effCmd = ""
					sv.Transport = ""
				}
				if sv.Harness == "claude" {
					if ov.Transport != "" {
						sv.Transport = ov.Transport
					} else if sv.Transport == "" {
						sv.Transport = harness.TransportLocal
					}
				} else {
					sv.Transport = ""
				}
				sv.Model = ov.Model
				sv.Effort = ov.Effort
				sv.UpdatedBy = ov.UpdatedBy
				if !ov.UpdatedAt.IsZero() {
					at := ov.UpdatedAt
					sv.UpdatedAt = &at
				}
			}
			sv.Provider = factory.ProviderFamily(sv.Harness, sv.Model, effCmd)
			mv.Stages = append(mv.Stages, sv)
		}
		view.Modes = append(view.Modes, mv)
	}
	if warnings := factory.AutoProviderWarnings(modes, factoryOverrides); len(warnings) > 0 {
		view.Warnings = warnings
	}
	return view, nil
}

func (s *Server) getAutoSettings(w http.ResponseWriter, r *http.Request, _ string) {
	view, err := s.buildAutoSettingsView(r.Context(), s.state())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) updateAutoSettings(w http.ResponseWriter, r *http.Request, tokenName string) {
	var request struct {
		Mode      string              `json:"mode"`
		Overrides []autoOverrideInput `json:"overrides"`
	}
	if !decodeJSON(w, r, maxRequestBytes, &request) {
		return
	}
	st := s.state()
	routerName, modes := st.factory.AutoModes()
	if routerName == "" || len(modes) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("no auto routing pipeline is configured in the factory"))
		return
	}
	modeMap := make(map[string]factory.AutoModeSpec, len(modes))
	stageMap := make(map[string]factory.AutoStageSpec)
	for _, m := range modes {
		modeMap[m.Mode] = m
		for _, stage := range m.Stages {
			stageMap[m.Mode+"\x00"+stage.Stage] = stage
		}
	}
	targetMode := strings.TrimSpace(request.Mode)
	if targetMode != "" {
		if _, ok := modeMap[targetMode]; !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("unknown auto mode %q", targetMode))
			return
		}
	}

	seen := map[string]bool{}
	toSave := make([]tickets.AutoStageOverride, 0, len(request.Overrides))
	for _, in := range request.Overrides {
		mode := strings.TrimSpace(in.Mode)
		if mode == "" {
			mode = targetMode
		}
		stage := strings.TrimSpace(in.Stage)
		if targetMode != "" && mode != targetMode {
			writeError(w, http.StatusBadRequest, fmt.Errorf("override mode %q does not match requested mode %q", mode, targetMode))
			return
		}
		spec, ok := stageMap[mode+"\x00"+stage]
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("unknown auto mode stage %s/%s", mode, stage))
			return
		}
		key := mode + "\x00" + stage
		if seen[key] {
			writeError(w, http.StatusBadRequest, fmt.Errorf("duplicate override for %s/%s", mode, stage))
			return
		}
		seen[key] = true

		h := strings.TrimSpace(in.Harness)
		if h == "" {
			h = spec.DefaultHarness
		}
		if _, ok := harness.Find(h); !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: unknown harness %q", mode, stage, h))
			return
		}
		transport := strings.TrimSpace(in.Transport)
		if h == "claude" {
			if transport == "" {
				if spec.DefaultHarness == "claude" && spec.DefaultTransport != "" {
					transport = spec.DefaultTransport
				} else {
					transport = harness.TransportLocal
				}
			}
			if err := harness.ValidateTransport(h, transport); err != nil {
				writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: %w", mode, stage, err))
				return
			}
		} else {
			if transport != "" {
				if err := harness.ValidateTransport(h, transport); err != nil {
					writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: %w", mode, stage, err))
					return
				}
			}
			transport = ""
		}
		model := strings.TrimSpace(in.Model)
		if err := validateAutoModel(model); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: %w", mode, stage, err))
			return
		}
		effort := strings.TrimSpace(in.Effort)
		if err := harness.ValidateEffort(effort); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: %w", mode, stage, err))
			return
		}
		if spec.CodexSandbox && h != "codex" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: cannot change harness of sandboxed codex agent %q", mode, stage, spec.AgentName))
			return
		}
		if spec.HasMaxTokens && h == "claude" && transport == harness.TransportVM {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s/%s: %w", mode, stage, harness.ErrCloudBudget))
			return
		}
		// Skip storing rows that match the factory defaults verbatim so clearing
		// back to defaults leaves no stale override row.
		if h == spec.DefaultHarness && transport == spec.DefaultTransport && model == spec.DefaultModel && effort == spec.DefaultEffort {
			continue
		}
		toSave = append(toSave, tickets.AutoStageOverride{
			Mode:      mode,
			Stage:     stage,
			Harness:   h,
			Transport: transport,
			Model:     model,
			Effort:    effort,
		})
	}

	actorID, actorName := s.actorInfo(r, tokenName)
	var err error
	if targetMode != "" {
		err = s.store.ReplaceAutoModeOverrides(r.Context(), targetMode, toSave, actorName)
	} else {
		err = s.store.ReplaceAutoStageOverrides(r.Context(), toSave, actorName)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	target := "auto"
	if targetMode != "" {
		target = "auto/" + targetMode
	}
	s.audit(r, "settings.auto.updated", actorID, actorName, target, "succeeded", slog.Int("overrides", len(toSave)))
	view, err := s.buildAutoSettingsView(r.Context(), st)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) resetAutoSettings(w http.ResponseWriter, r *http.Request, tokenName string) {
	st := s.state()
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	if mode != "" {
		_, modes := st.factory.AutoModes()
		valid := slices.ContainsFunc(modes, func(m factory.AutoModeSpec) bool { return m.Mode == mode })
		if !valid {
			writeError(w, http.StatusBadRequest, fmt.Errorf("unknown auto mode %q", mode))
			return
		}
	}
	if err := s.store.ResetAutoStageOverrides(r.Context(), mode); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	actorID, actorName := s.actorInfo(r, tokenName)
	target := "auto"
	if mode != "" {
		target = "auto/" + mode
	}
	s.audit(r, "settings.auto.reset", actorID, actorName, target, "succeeded")
	view, err := s.buildAutoSettingsView(r.Context(), st)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
