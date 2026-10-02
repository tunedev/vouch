package review

// Snapshot pins the code a review covers: the merge-base commit and the trees at head and at merge-base.
type Snapshot struct {
	MergeBase string
	HeadTree  string
	BaseTree  string
}

// Key identifies the diff from the merge-base tree to the head tree, whatever commits carry them.
func (s Snapshot) Key() string { return s.HeadTree[:12] + "-" + s.BaseTree[:12] }
