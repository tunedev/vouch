package review

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

// AckStatement is what a signer signs: a person vouches for the code identified by Key in Repo.
type AckStatement struct {
	V        int       `json:"v"`
	Repo     string    `json:"repo"`
	Key      string    `json:"key"`
	HeadTree string    `json:"head_tree"`
	BaseTree string    `json:"base_tree"`
	ReviewID string    `json:"review_id"`
	SignedAt time.Time `json:"signed_at"`
}

var (
	keyShape  = regexp.MustCompile(`^[0-9a-f]{12}-[0-9a-f]{12}$`)
	treeShape = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	idShape   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.-]{0,127}$`)
	repoShape = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
)

// ValidID reports whether id has the shape of a review id: no path separators or glob metacharacters.
func ValidID(id string) bool { return idShape.MatchString(id) }

func NewAckStatement(m Meta, at time.Time) AckStatement {
	return AckStatement{V: 1, Repo: m.Repo.String(), Key: m.Key, HeadTree: m.HeadTree, BaseTree: m.BaseTree,
		ReviewID: m.ID, SignedAt: at.UTC()}
}

// Validate rejects a statement whose fields are not the shapes a review produces.
func (s AckStatement) Validate() error {
	if s.Key == "" || s.HeadTree == "" || s.BaseTree == "" {
		return errors.New("review has no tree key: run vouch review --refresh, then ack again")
	}
	switch {
	case s.V != 1:
		return fmt.Errorf("statement version %d, want 1", s.V)
	case !repoShape.MatchString(s.Repo):
		return fmt.Errorf("statement repo %q is not host/owner/name", s.Repo)
	case !keyShape.MatchString(s.Key):
		return fmt.Errorf("statement key %q is not <12 hex>-<12 hex>", s.Key)
	case !treeShape.MatchString(s.HeadTree) || !treeShape.MatchString(s.BaseTree):
		return errors.New("statement trees are not object ids")
	case !ValidID(s.ReviewID):
		return fmt.Errorf("statement review id %q has unexpected characters", s.ReviewID)
	case s.SignedAt.IsZero():
		return errors.New("statement has no signed_at")
	}
	return nil
}
