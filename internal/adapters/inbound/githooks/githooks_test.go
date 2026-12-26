package githooks

import (
	"reflect"
	"strings"
	"testing"
)

func TestPushedRefsSkipsDeletionsAndTags(t *testing.T) {
	zero := strings.Repeat("0", 40)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	in := "refs/heads/feat " + a + " refs/heads/feat " + zero + "\n" +
		"(delete) " + zero + " refs/heads/gone " + b + "\n" +
		"refs/tags/v1 " + b + " refs/tags/v1 " + zero + "\n" +
		"refs/heads/main " + b + " refs/heads/main " + a + "\n"
	want := []Pushed{{"refs/heads/feat", a}, {"refs/heads/main", b}}
	if got := PushedRefs(strings.NewReader(in)); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}
