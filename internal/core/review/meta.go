package review

import "time"

type Meta struct {
	ID              string    `json:"id"`
	Repo            RepoID    `json:"repo"`
	Kind            Kind      `json:"kind"`
	Label           string    `json:"label"`
	Slug            string    `json:"slug"`
	PR              int       `json:"pr,omitempty"`
	BaseSHA         string    `json:"base_sha"`
	HeadSHA         string    `json:"head_sha"`
	MergeBase       string    `json:"merge_base"`
	Key             string    `json:"key"`
	HeadTree        string    `json:"head_tree"`
	BaseTree        string    `json:"base_tree"`
	RulesHash       string    `json:"rules_hash,omitempty"`
	Reviewer        string    `json:"reviewer"`
	ReviewerVersion string    `json:"reviewer_version"`
	Model           string    `json:"model"`
	StartedAt       time.Time `json:"started_at"`
	DurationMS      int64     `json:"duration_ms"`
	PostedURL       string    `json:"posted_url,omitempty"`
}

type Review struct {
	Meta     Meta
	Result   Result
	Markdown string
	Prompt   string
	AckedAt  time.Time
}

func NewID(at time.Time, slug, head string) string {
	return at.Format("2006-01-02T150405.000") + "-" + slug + "-" + short(head)
}
