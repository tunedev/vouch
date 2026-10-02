package githooks

import (
	"reflect"
	"strings"
	"testing"
)

func TestPushedRevsSkipsDeletionsAndTags(t *testing.T) {
	zero := strings.Repeat("0", 40)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	in := "refs/heads/feat " + a + " refs/heads/feat " + zero + "\n" +
		"(delete) " + zero + " refs/heads/gone " + b + "\n" +
		"refs/tags/v1 " + b + " refs/tags/v1 " + zero + "\n" +
		"refs/heads/main " + b + " refs/heads/main " + a + "\n"
	if got := PushedRevs(strings.NewReader(in)); !reflect.DeepEqual(got, []string{a, b}) {
		t.Fatalf("got %v", got)
	}
}
