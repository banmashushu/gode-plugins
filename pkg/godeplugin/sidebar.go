package godeplugin

// ViewOptions holds the query controls for one tab. A nil *ViewOptions in
// ViewQueryParams identifies a v1 host with only filter chips and search.
type ViewOptions struct {
	Facets    map[string][]string `json:"facets,omitempty"`
	Sort      string              `json:"sort,omitempty"`
	Direction string              `json:"direction,omitempty"` // asc or desc
	Scope     string              `json:"scope,omitempty"`
}

type ViewControls struct {
	QueryOverridesFilter bool         `json:"queryOverridesFilter,omitempty"`
	Menu                 bool         `json:"menu,omitempty"` // choose the view from a menu instead of chips
	Fields               []ViewField  `json:"fields,omitempty"`
	Sorts                []ViewSort   `json:"sorts,omitempty"`
	Scopes               []ViewFilter `json:"scopes,omitempty"`
	DefaultScope         string       `json:"defaultScope,omitempty"`
	Saved                []ViewPreset `json:"saved,omitempty"`
	SaveAction           string       `json:"saveAction,omitempty"`
	DeleteAction         string       `json:"deleteAction,omitempty"`
	ScopeHint            string       `json:"scopeHint,omitempty"`
}

type ViewField struct {
	ID      string       `json:"id"`
	Label   string       `json:"label"`
	Options []ViewFilter `json:"options,omitempty"`
	Single  bool         `json:"single,omitempty"`
	// A non-empty placeholder enables a typed value, e.g. an account ID.
	Placeholder string `json:"placeholder,omitempty"`
	// DateRange accepts an additional inclusive ISO date pair, joined by "..".
	DateRange bool `json:"dateRange,omitempty"`
}

type ViewSort struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Direction string `json:"direction,omitempty"` // empty for a fixed ranking
	Hint      string `json:"hint,omitempty"`
}

// ViewPreset is serialized as the save action payload. Delete uses the name.
type ViewPreset struct {
	Name     string      `json:"name"`
	FilterID string      `json:"filterId"`
	Query    string      `json:"query,omitempty"`
	Options  ViewOptions `json:"options"`
}

// ViewCard adds a key, priority and timing to an ordinary two-line view item.
type ViewCard struct {
	Key          string `json:"key"`
	Priority     string `json:"priority,omitempty"`
	PriorityTone string `json:"priorityTone,omitempty"`
	Deadline     string `json:"deadline,omitempty"`
	DeadlineTone string `json:"deadlineTone,omitempty"`
	Remaining    string `json:"remaining,omitempty"`
}

type ViewSection struct {
	Items     []ViewItem `json:"items,omitempty"`
	Collapsed bool       `json:"collapsed,omitempty"`
	Preview   int        `json:"preview,omitempty"`
}

type DocumentDetails struct {
	BodyHeading string        `json:"bodyHeading,omitempty"`
	Heading     string        `json:"heading,omitempty"`
	QuickAction *ActionButton `json:"quickAction,omitempty"`
	Related     []LinkedItem  `json:"related,omitempty"`
	Estimate    string        `json:"estimate,omitempty"`
	Spent       string        `json:"spent,omitempty"`
	Remaining   string        `json:"remaining,omitempty"`
	Progress    float32       `json:"progress,omitempty"`
	// ProgressActionID optionally binds the progress area to a declared
	// DocumentView.Actions entry. Older hosts can use the toolbar action.
	ProgressActionID string `json:"progressActionId,omitempty"`
}
