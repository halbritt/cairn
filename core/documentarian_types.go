package core

import "time"

// A brief is one version of the campaign-scoped Class A document.
type DocumentarianBrief struct {
	Revision
	Headline string    `json:"headline"`
	Body     string    `json:"body"`
	Writer   string    `json:"writer"`
	AsOf     time.Time `json:"as_of"`
	Evidence []int64   `json:"evidence"`
}

type DocumentarianTopic struct {
	Evidence []int64 `json:"evidence,omitempty"`
	Revision
	Key  string `json:"key"`
	Body string `json:"body"`
}

type DocumentarianStatusRequest struct {
	Evidence []int64 `json:"evidence,omitempty"`
	Topic    string  `json:"topic,omitempty"`
	Repo     string  `json:"repo,omitempty"`
	Campaign string  `json:"campaign"`
}

type DocumentarianFailure struct {
	Code string    `json:"code"`
	At   time.Time `json:"at"`
}
type DocumentarianStatus struct {
	LatestFailure *DocumentarianFailure `json:"latest_failure,omitempty"`

	Evidence          []DocumentarianChange `json:"evidence,omitempty"`
	Norms             []DocumentarianTopic  `json:"norms,omitempty"`
	Topic             *DocumentarianTopic   `json:"topic,omitempty"`
	Campaign          string                `json:"campaign"`
	Active            bool                  `json:"active"`
	Holder            string                `json:"holder,omitempty"`
	HolderExecutionID string                `json:"holder_execution_id,omitempty"`
	Online            bool                  `json:"online"`
	BindingRevision   int64                 `json:"binding_revision"`
	Brief             *DocumentarianBrief   `json:"brief,omitempty"`
	Pending           int64                 `json:"pending"`
	OldestPending     *time.Time            `json:"oldest_pending,omitempty"`
	LatestPending     *time.Time            `json:"latest_pending,omitempty"`
	LastReviewed      *time.Time            `json:"last_reviewed,omitempty"`
}

type DocumentarianProposalRequest struct {
	RequestID string            `json:"request_id"`
	Repo      string            `json:"repo,omitempty"`
	Campaign  string            `json:"campaign"`
	Body      string            `json:"body"`
	Topic     string            `json:"topic,omitempty"`
	Target    *RecordVersionRef `json:"target,omitempty"`
	Source    *RecordVersionRef `json:"source,omitempty"`
}

type DocumentarianClaimRequest struct {
	RequestID string `json:"request_id"`
	Repo      string `json:"repo,omitempty"`
	Campaign  string `json:"campaign"`
}
type DocumentarianChange struct {
	Disposition string            `json:"disposition,omitempty"`
	ID          int64             `json:"id"`
	Kind        string            `json:"kind"`
	Key         string            `json:"key"`
	Summary     string            `json:"summary"`
	Source      *RecordVersionRef `json:"source,omitempty"`
	Result      *RecordVersionRef `json:"result,omitempty"`
}

type DocumentarianDelta struct {
	Token     string                `json:"token,omitempty"`
	Entries   []DocumentarianChange `json:"entries"`
	ExpiresAt *time.Time            `json:"expires_at,omitempty"`
}

type DocumentarianBriefEdit struct {
	ExpectedVersion int     `json:"expected_version"`
	Headline        string  `json:"headline"`
	Body            string  `json:"body"`
	Evidence        []int64 `json:"evidence"`
}

// A selector is only a relevance filter. Visibility and campaign membership
// are checked independently for every delivery.
type DocumentarianSelector struct {
	Projects  []string `json:"projects,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	Harnesses []string `json:"harnesses,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
}
type DocumentarianTopicEdit struct {
	Hydrate *DocumentarianSelector `json:"hydrate,omitempty"`

	Key             string            `json:"key"`
	ExpectedVersion int               `json:"expected_version"`
	Body            string            `json:"body,omitempty"`
	Sections        map[string]string `json:"sections,omitempty"`
	Evidence        []int64           `json:"evidence"`
}
type DocumentarianApplyRequest struct {
	RequestID    string                   `json:"request_id"`
	Repo         string                   `json:"repo,omitempty"`
	Campaign     string                   `json:"campaign"`
	Token        string                   `json:"token,omitempty"`
	Brief        *DocumentarianBriefEdit  `json:"brief,omitempty"`
	Topics       []DocumentarianTopicEdit `json:"topics,omitempty"`
	Dispositions map[int64]string         `json:"dispositions,omitempty"`
}
type DocumentarianApplyResult struct {
	Brief     *Revision           `json:"brief,omitempty"`
	Topics    map[string]Revision `json:"topics,omitempty"`
	Processed int                 `json:"processed"`
}
