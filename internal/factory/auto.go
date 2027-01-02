package factory

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/owainlewis/machinist/internal/harness"
)

// AutoStageOverride is a runtime override for one stage of an Auto mode.
type AutoStageOverride struct {
	Mode      string `json:"mode"`
	Stage     string `json:"stage"`
	Harness   string `json:"harness,omitempty"`
	Transport string `json:"transport,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
}

// AutoStageSpec describes a discovered stage inside an Auto mode pipeline.
type AutoStageSpec struct {
	Stage            string `json:"stage"`
	Role             string `json:"role,omitempty"`
	AgentName        string `json:"agent_name"`
	DefaultHarness   string `json:"default_harness"`
	DefaultTransport string `json:"default_transport,omitempty"`
	DefaultModel     string `json:"default_model,omitempty"`
	DefaultEffort    string `json:"default_effort,omitempty"`
	DefaultCommand   string `json:"default_command,omitempty"`
	HasMaxTokens     bool   `json:"has_max_tokens,omitempty"`
	CodexSandbox     bool   `json:"codex_sandbox,omitempty"`
}

// AutoModeSpec describes the Auto router (triage) or one of its route_targets.
type AutoModeSpec struct {
	Mode        string          `json:"mode"`
	Kind        string          `json:"kind"` // "triage" or "execution"
	Description string          `json:"description,omitempty"`
	Stages      []AutoStageSpec `json:"stages"`
}

// AutoWarning is a non-blocking warning when roles in an execution mode share
// a model provider family.
type AutoWarning struct {
	Mode     string   `json:"mode"`
	Provider string   `json:"provider"`
	Stages   []string `json:"stages"`
	Message  string   `json:"message"`
}

var (
	tierOrder      = map[string]int{"simple": 0, "standard": 1, "complex": 2, "critical": 3}
	ompWrapperRe   = regexp.MustCompile(`^omp-(luna|sol|astra|terra)\.sh$`)
	ompProfileCap  = map[string]string{"luna": "omp-luna", "terra": "omp-terra", "sol": "omp-sol", "astra": "omp-astra"}
	ompProfileName = map[string]string{
		"luna":  "openai-codex/gpt-6-luna",
		"terra": "openai-codex/gpt-6.1-terra",
		"sol":   "openai-codex/gpt-6.2-sol",
		"astra": "openai-codex/gpt-6.3-astra",
	}
)

func autoStageRole(modeKind, stepName string) string {
	if modeKind == "triage" || stepName == "triage" {
		return "triage"
	}
	switch stepName {
	case "tests-first":
		return "test_author"
	case "implement":
		return "builder"
	case "review":
		return "reviewer"
	case "revise":
		return "reviser"
	case "confidence":
		return "confidence"
	default:
		return ""
	}
}

func normalizeDefaultAgent(a harness.Agent) (h, transport, model, effort string) {
	h, model, effort = a.Harness, a.Model, a.Effort
	if h == "claude" {
		if a.IsClaudeCloud() {
			transport = harness.TransportVM
		} else {
			transport = harness.TransportLocal
		}
		return h, transport, model, effort
	}
	if (h == "pi" || h == "omp") && model == "" && a.Program != "" {
		if m := ompWrapperRe.FindStringSubmatch(a.Program); m != nil {
			return "omp", "", ompProfileName[m[1]], effort
		}
		switch a.Program {
		case "classify-omp.sh":
			return "omp", "", "openai-codex/gpt-6-luna", effort
		case "omp-grok.sh":
			return "omp", "", "grok", effort
		case "omp-deepseek.sh":
			return "omp", "", "deepseek", effort
		}
	}
	return h, "", model, effort
}

// AutoModes dynamically discovers the Auto router pipeline (preferring "auto"
// when multiple routers exist) and all of its route_targets pipelines, along
// with their agent-bearing stages and normalized factory defaults.
func (f *Factory) AutoModes() (string, []AutoModeSpec) {
	if f == nil || len(f.Presets) == 0 {
		return "", nil
	}
	var routerName string
	if p, ok := f.Presets["auto"]; ok && len(p.RouteTargets) > 0 {
		routerName = "auto"
	} else {
		for _, name := range slices.Sorted(maps.Keys(f.Presets)) {
			if len(f.Presets[name].RouteTargets) > 0 {
				routerName = name
				break
			}
		}
	}
	if routerName == "" {
		return "", nil
	}

	buildMode := func(name, kind string) AutoModeSpec {
		p := f.Presets[name]
		spec := AutoModeSpec{
			Mode:        name,
			Kind:        kind,
			Description: p.Description,
			Stages:      []AutoStageSpec{},
		}
		for _, step := range p.Steps {
			if step.Gate != nil || step.Trigger != nil {
				continue
			}
			effective := p.EffectiveStep(step)
			resolved := f.stepResolvedAgents(effective)
			if len(resolved) == 0 {
				continue
			}
			primary := resolved[0]
			dh, dt, dm, de := normalizeDefaultAgent(primary)
			var sandbox bool
			for _, ref := range f.stepReferencedAgents(step) {
				if ref.Name == primary.Name && ref.CodexSandbox != "" {
					sandbox = true
					break
				}
			}
			spec.Stages = append(spec.Stages, AutoStageSpec{
				Stage:            step.Name,
				Role:             autoStageRole(kind, step.Name),
				AgentName:        primary.Name,
				DefaultHarness:   dh,
				DefaultTransport: dt,
				DefaultModel:     dm,
				DefaultEffort:    de,
				DefaultCommand:   primary.Program,
				HasMaxTokens:     effective.MaxTokens > 0,
				CodexSandbox:     sandbox,
			})
		}
		return spec
	}

	modes := []AutoModeSpec{buildMode(routerName, "triage")}
	targets := slices.Clone(f.Presets[routerName].RouteTargets)
	sort.Slice(targets, func(i, j int) bool {
		oi, oki := tierOrder[targets[i]]
		oj, okj := tierOrder[targets[j]]
		switch {
		case oki && okj:
			return oi < oj
		case oki:
			return true
		case okj:
			return false
		default:
			return targets[i] < targets[j]
		}
	})
	for _, target := range targets {
		if _, ok := f.Presets[target]; ok {
			modes = append(modes, buildMode(target, "execution"))
		}
	}
	return routerName, modes
}

// ProviderFamily infers the model provider family ("anthropic", "google",
// "openai", "xai", "deepseek", or "") from model, command wrapper, or harness.
func ProviderFamily(harnessName, model, command string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	c := strings.ToLower(strings.TrimSpace(command))
	switch {
	case strings.Contains(m, "claude") || strings.Contains(m, "anthropic") ||
		strings.Contains(m, "sonnet") || strings.Contains(m, "opus") ||
		strings.Contains(m, "haiku") || strings.Contains(m, "fable"):
		return "anthropic"
	case strings.Contains(m, "gemini") || strings.Contains(m, "helium") ||
		strings.Contains(m, "neon") || strings.Contains(m, "hydrogen") ||
		strings.Contains(m, "google"):
		return "google"
	case strings.Contains(m, "openai") || strings.Contains(m, "gpt") ||
		strings.Contains(m, "luna") || strings.Contains(m, "sol") ||
		strings.Contains(m, "astra") || strings.Contains(m, "terra") ||
		strings.Contains(m, "codex"):
		return "openai"
	case strings.Contains(m, "grok") || strings.Contains(m, "xai"):
		return "xai"
	case strings.Contains(m, "deepseek"):
		return "deepseek"
	}
	switch {
	case strings.Contains(c, "claude"):
		return "anthropic"
	case strings.Contains(c, "agy") || strings.Contains(c, "neon") || strings.Contains(c, "helium"):
		return "google"
	case strings.Contains(c, "omp-luna") || strings.Contains(c, "omp-sol") ||
		strings.Contains(c, "omp-astra") || strings.Contains(c, "omp-terra") ||
		strings.Contains(c, "classify-omp"):
		return "openai"
	case strings.Contains(c, "grok"):
		return "xai"
	case strings.Contains(c, "deepseek"):
		return "deepseek"
	}
	switch harnessName {
	case "claude":
		return "anthropic"
	case "agy":
		return "google"
	case "codex":
		return "openai"
	default:
		return ""
	}
}

func providerDisplayName(provider string) string {
	switch provider {
	case "anthropic":
		return "Anthropic"
	case "google":
		return "Google"
	case "openai":
		return "OpenAI"
	case "xai":
		return "xAI"
	case "deepseek":
		return "DeepSeek"
	default:
		return provider
	}
}

// AutoProviderWarnings returns non-blocking warnings when two or more of
// test_author, builder, and reviewer in an execution mode share a provider.
func AutoProviderWarnings(modes []AutoModeSpec, overrides map[string]AutoStageOverride) []AutoWarning {
	var warnings []AutoWarning
	for _, mode := range modes {
		if mode.Kind != "execution" {
			continue
		}
		byProvider := map[string][]string{}
		for _, stage := range mode.Stages {
			if stage.Role != "test_author" && stage.Role != "builder" && stage.Role != "reviewer" {
				continue
			}
			effH, effM, effC := stage.DefaultHarness, stage.DefaultModel, stage.DefaultCommand
			if ov, ok := overrides[mode.Mode+"\x00"+stage.Stage]; ok {
				if ov.Harness != "" && ov.Harness != effH {
					effH = ov.Harness
					effC = ""
				} else if ov.Model != stage.DefaultModel {
					effC = ""
				}
				effM = ov.Model
			}
			provider := ProviderFamily(effH, effM, effC)
			if provider == "" {
				continue
			}
			byProvider[provider] = append(byProvider[provider], fmt.Sprintf("%s (%s)", stage.Stage, stage.Role))
		}
		for _, provider := range slices.Sorted(maps.Keys(byProvider)) {
			stages := byProvider[provider]
			if len(stages) < 2 {
				continue
			}
			warnings = append(warnings, AutoWarning{
				Mode:     mode.Mode,
				Provider: provider,
				Stages:   stages,
				Message:  fmt.Sprintf("%s: %s all use %s; distinct providers are recommended.", mode.Mode, strings.Join(stages, ", "), providerDisplayName(provider)),
			})
		}
	}
	return warnings
}

func isWrapperProgram(program string) bool {
	if program == "" {
		return false
	}
	if program == "classify-omp.sh" || harness.CloudProgram(program) {
		return true
	}
	return strings.HasPrefix(program, "omp-") && strings.HasSuffix(program, ".sh")
}

func agentCapabilityLabel(agent harness.Agent) string {
	switch agent.Harness {
	case "claude":
		if agent.IsClaudeCloud() {
			return "claude-cloud"
		}
		return ""
	case "agy":
		switch agent.Model {
		case "gemini-4-neon-high":
			return "neon-high"
		case "gemini-helium-high":
			return "helium-high"
		default:
			return ""
		}
	case "omp", "pi":
		if m := ompWrapperRe.FindStringSubmatch(agent.Program); m != nil {
			return ompProfileCap[m[1]]
		}
		if agent.Program == "classify-omp.sh" {
			return "omp-luna"
		}
		lower := strings.ToLower(agent.Model)
		for profile, label := range ompProfileCap {
			if strings.HasSuffix(lower, "-"+profile) || strings.HasSuffix(lower, "/"+profile) {
				return label
			}
		}
		return ""
	default:
		return ""
	}
}

// ApplyAutoOverrides applies DB-backed Auto stage overrides for preset.Name
// without mutating f or its shared Files map. It returns the effective Preset,
// effective control-dir Files (with overridden agent markdown rendered), and
// effective required harness names for runner routing.
func (f *Factory) ApplyAutoOverrides(preset Preset, overrides []AutoStageOverride) (Preset, map[string]string, []string) {
	if f == nil || len(overrides) == 0 {
		if f == nil {
			return preset, nil, nil
		}
		return preset, f.Files, f.Needs(preset)
	}
	byStage := map[string]AutoStageOverride{}
	for _, ov := range overrides {
		if ov.Mode == preset.Name && ov.Stage != "" {
			byStage[ov.Stage] = ov
		}
	}
	if len(byStage) == 0 {
		return preset, f.Files, f.Needs(preset)
	}

	files := maps.Clone(f.Files)
	out := preset
	out.Steps = slices.Clone(preset.Steps)
	out.RequiredLabels = slices.Clone(preset.RequiredLabels)
	out.RunsOn = slices.Clone(preset.RunsOn)

	origCapLabels := map[string]bool{}
	agentRefCount := map[string]int{}
	for _, step := range preset.Steps {
		for _, a := range f.stepResolvedAgents(preset.EffectiveStep(step)) {
			agentRefCount[a.Name]++
			if lbl := agentCapabilityLabel(a); lbl != "" {
				origCapLabels[lbl] = true
			}
		}
	}

	overriddenByStage := map[string]harness.Agent{}
	overriddenAny := false
	for i, step := range out.Steps {
		ov, ok := byStage[step.Name]
		if !ok || step.Gate != nil || step.Trigger != nil {
			continue
		}
		refs := f.stepReferencedAgents(step)
		if len(refs) == 0 {
			continue
		}
		primary := refs[0]
		effective := out.EffectiveStep(step)
		updated, err := primary.Override(effective.Harness, effective.Model)
		if err != nil {
			continue
		}
		if ov.Harness != "" && ov.Harness != updated.Harness {
			if _, ok := harness.Find(ov.Harness); !ok {
				continue
			}
			if updated.CodexSandbox != "" {
				continue
			}
			updated.Harness = ov.Harness
			updated.Model = ""
			updated.Program = ""
			updated.Transport = ""
			updated.Effort = ""
		}
		if updated.Harness == "claude" {
			switch ov.Transport {
			case harness.TransportVM:
				updated.Transport = harness.TransportVM
				if _, hasScript := files["scripts/"+harness.CloudStageScript]; hasScript {
					updated.Program = harness.CloudStageScript
				} else {
					updated.Program = ""
				}
			case harness.TransportLocal:
				updated.Transport = harness.TransportLocal
				updated.Program = ""
			}
		} else {
			updated.Transport = ""
			if isWrapperProgram(updated.Program) {
				updated.Program = ""
			}
		}
		updated.Model = ov.Model
		updated.Effort = ov.Effort

		targetName := primary.Name
		if agentRefCount[primary.Name] > 1 && len(refs) == 1 {
			alias := primary.Name + "--" + step.Name
			re := regexp.MustCompile(`(machinist\s+agent\s+"?)` + regexp.QuoteMeta(primary.Name) + `("?(?:$|\s|;|&|\|))`)
			replaced := re.ReplaceAllString(out.Steps[i].Run, "${1}"+alias+"${2}")
			if replaced != out.Steps[i].Run {
				out.Steps[i].Run = replaced
				targetName = alias
				updated.Name = alias
			}
		}
		if rendered, err := updated.Render(); err == nil {
			if files == nil {
				files = map[string]string{}
			}
			files["agents/"+targetName+".md"] = rendered
		}
		overriddenByStage[step.Name+"\x00"+primary.Name] = updated
		overriddenAny = true
		// Only set step-level env overrides for single-agent steps so multi-agent
		// steps (such as revise invoking both reviser and reviewer) do not leak
		// the primary agent's override onto the second agent.
		if len(refs) == 1 {
			out.Steps[i].Harness = updated.Harness
			out.Steps[i].Model = updated.Model
			out.Steps[i].Effort = updated.Effort
			out.Steps[i].Transport = updated.Transport
		}
	}

	if !overriddenAny {
		return preset, f.Files, f.Needs(preset)
	}

	effCapLabels := map[string]bool{}
	needsSet := map[string]bool{}
	for _, step := range out.Steps {
		for _, a := range f.stepResolvedAgents(out.EffectiveStep(step)) {
			if rep, ok := overriddenByStage[step.Name+"\x00"+a.Name]; ok {
				a = rep
			}
			if lbl := agentCapabilityLabel(a); lbl != "" {
				effCapLabels[lbl] = true
			}
			if a.Program == "" && !a.IsClaudeCloud() {
				needsSet[a.Harness] = true
			}
		}
	}
	// Include aliased per-stage agents (not present in f.Agents) in effective labels/needs.
	for _, a := range overriddenByStage {
		if lbl := agentCapabilityLabel(a); lbl != "" {
			effCapLabels[lbl] = true
		}
		if a.Program == "" && !a.IsClaudeCloud() {
			needsSet[a.Harness] = true
		}
	}

	// Adjust capability labels in RequiredLabels / RunsOn by the delta caused
	// by the overrides, leaving unrelated host labels untouched.
	removeLabels := map[string]bool{}
	for lbl := range origCapLabels {
		if !effCapLabels[lbl] {
			removeLabels[lbl] = true
		}
	}
	if len(removeLabels) > 0 {
		out.RequiredLabels = slices.DeleteFunc(out.RequiredLabels, func(lbl string) bool { return removeLabels[lbl] })
		out.RunsOn = slices.DeleteFunc(out.RunsOn, func(lbl string) bool { return removeLabels[lbl] })
	}
	for _, lbl := range slices.Sorted(maps.Keys(effCapLabels)) {
		if !origCapLabels[lbl] && !slices.Contains(out.RequiredLabels, lbl) {
			out.RequiredLabels = append(out.RequiredLabels, lbl)
		}
	}

	needs := make([]string, 0, len(needsSet))
	for name := range needsSet {
		needs = append(needs, name)
	}
	sort.Strings(needs)
	return out, files, needs
}
