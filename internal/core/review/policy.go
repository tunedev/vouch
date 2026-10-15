package review

import "time"

// Policy is how the gate and the poster treat one repo's reviews.
type Policy struct {
	GateSeverity Severity      // findings at or above it block a push
	AckBelow     bool          // findings below GateSeverity need an ack to pass
	PostReviews  bool          // after a push, post the review to the PR whose head is the pushed sha
	PostWait     time.Duration // how long the poster waits for that PR
}
