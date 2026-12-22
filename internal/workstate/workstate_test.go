package workstate

import (
	"reflect"
	"testing"
)

func TestChanged(t *testing.T) {
	recorded := State{Head: "h1", Paths: map[string]string{"a": "1", "gone": "missing"}}
	for _, test := range []struct {
		name     string
		recorded State
		current  State
		differs  []string
		present  map[string]string
		untracked,
		distrusted []string
		want []string
	}{
		{name: "identical", recorded: recorded, current: State{Head: "h1", Paths: map[string]string{"a": "1", "gone": "missing"}}},
		{name: "other bytes", recorded: recorded, current: State{Head: "h1", Paths: map[string]string{"a": "2", "gone": "missing"}}, want: []string{"a"}},
		{name: "new path", recorded: recorded, current: State{Head: "h1", Paths: map[string]string{"a": "1", "gone": "missing", "b": "1"}}, want: []string{"b"}},
		{name: "reverted to head", recorded: recorded, current: State{Head: "h1", Paths: map[string]string{"gone": "missing"}}, present: map[string]string{"a": "0"}, want: []string{"a"}},
		{name: "committed as tested", recorded: recorded, current: State{Head: "h2", Paths: map[string]string{}}, differs: []string{"a", "gone"}, present: map[string]string{"a": "1", "gone": "missing"}},
		{name: "commit brought another change", recorded: recorded, current: State{Head: "h2", Paths: map[string]string{}}, differs: []string{"a", "gone", "c"}, present: map[string]string{"a": "1", "gone": "missing"}, want: []string{"c"}},
		{name: "dirty path equal to the old commit", recorded: recorded, current: State{Head: "h2", Paths: map[string]string{"a": "1", "gone": "missing", "back": "x"}}, differs: []string{"a", "gone"}},
		{name: "untracked after another commit", recorded: recorded, current: State{Head: "h2", Paths: map[string]string{"a": "1", "gone": "missing", "new": "x"}}, untracked: []string{"new"}, want: []string{"new"}},
		{name: "untrusted identity", recorded: recorded, current: State{Head: "h1", Paths: map[string]string{"a": "1", "gone": "missing"}}, distrusted: []string{"1"}, want: []string{"a"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			has := func(values []string, value string) bool {
				for _, candidate := range values {
					if candidate == value {
						return true
					}
				}
				return false
			}
			got := Changed(test.recorded, Observation{
				Current: test.current, DiffersFromHead: test.differs,
				Untracked: func(path string) bool { return has(test.untracked, path) },
				Identity:  func(path string) string { return test.present[path] },
				Trusted:   func(identity string) bool { return !has(test.distrusted, identity) },
			})
			if len(got) != len(test.want) || len(got) > 0 && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Changed() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestDigestIgnoresMapOrderAndSeesEveryField(t *testing.T) {
	digest := func(state State) string {
		value, err := state.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	base := digest(State{Head: "h", Paths: map[string]string{"a": "1", "b": "2"}})
	if again := digest(State{Head: "h", Paths: map[string]string{"b": "2", "a": "1"}}); again != base {
		t.Fatal("map order changed the digest")
	}
	for _, other := range []State{
		{Head: "g", Paths: map[string]string{"a": "1", "b": "2"}},
		{Head: "h", Paths: map[string]string{"a": "1"}},
		{Head: "h", Paths: map[string]string{"a": "1", "b": "3"}},
	} {
		if digest(other) == base {
			t.Fatalf("%+v has the digest of another state", other)
		}
	}
}
