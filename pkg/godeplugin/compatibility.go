package godeplugin

import "slices"

// CapabilityProfile is an optional, deterministic marketplace summary.
// The host checks it against the actual package. It grants no authority.
type CapabilityProfile struct {
	Legacy    bool                  `json:"legacy,omitempty"`
	Providers []ProviderRequirement `json:"providers"`
}
type ProviderRequirement struct {
	ID           string     `json:"id"`
	Point        string     `json:"point"`
	Alternatives [][]string `json:"alternatives"`
}

func (m Manifest) CapabilityProfile() *CapabilityProfile {
	c := m.Contributes
	if len(c.Editors)+len(c.Panels) == 0 {
		return nil
	}
	p := &CapabilityProfile{Legacy: c.hasLegacyEntry()}
	add := func(id, point string, specs []RendererSpec) {
		e := ProviderRequirement{ID: id, Point: point}
		for _, r := range specs {
			caps := append([]string{CapabilitySurface, point + "/1", "ui." + r.Kind + "/1"}, r.Requires...)
			slices.Sort(caps)
			e.Alternatives = append(e.Alternatives, slices.Compact(caps))
		}
		p.Providers = append(p.Providers, e)
	}
	for _, e := range c.Editors {
		add(e.ID, "editor", e.Renderers)
	}
	for _, v := range c.Panels {
		add(v.ID, "panel", v.Renderers)
	}
	return p
}

// A command bound only to a surface is not by itself a usable fallback.
// Independent palette commands and settings actions still work on v1.
func (c ContributesSpec) hasLegacyEntry() bool {
	if len(c.SidebarViews)+len(c.StatusBar)+len(c.URLHosts)+len(c.SettingsActions) > 0 {
		return true
	}
	bound := make(map[string]bool)
	for _, m := range c.Menus {
		bound[m.Command] = true
	}
	for _, k := range c.Keybindings {
		bound[k.Command] = true
	}
	return slices.ContainsFunc(c.Commands, func(cmd CommandContribution) bool { return cmd.ID != "" && !bound[cmd.ID] })
}

// Compatibility considers each provider independently and preserves
// renderer order. A missing optional version cannot disable other entries.
func (p *CapabilityProfile) Compatibility(host []string) string {
	if p == nil {
		return "legacy"
	}
	usable := 0
	fallback := false
	for _, provider := range p.Providers {
		for i, alternative := range provider.Alternatives {
			if len(alternative) > 0 && !slices.ContainsFunc(alternative, func(c string) bool { return !ValidCapability(c) || !slices.Contains(host, c) }) {
				usable++
				fallback = fallback || i != 0
				break
			}
		}
	}
	switch {
	case usable == 0 && p.Legacy:
		return "legacy"
	case usable == 0:
		return "unsupported"
	case usable < len(p.Providers):
		return "partial"
	case fallback:
		return "fallback"
	default:
		return "supported"
	}
}
