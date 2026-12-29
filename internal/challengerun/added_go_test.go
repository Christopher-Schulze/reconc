//go:build !windows

package challengerun

import (
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

// addedGoKinds holds every way to write a Go function. Those with the ending
// Tested are noticed by a test, those with Silent are not. A method of a name that
// the language gives has its type for a name.
const addedGoKinds = `package v

import (
	"os"
	"sort"
	"strconv"
	"strings"
)

func PlainTested() int { return 2 }

func PlainSilent() int { return 2 }

func ImportTested() string { return strings.ToUpper("a") }

func ImportSilent() string { return strconv.Itoa(4) }

type ValueTested struct{ n int }

func (v ValueTested) Get() int { return 3 }

type ValueSilent struct{ n int }

func (v ValueSilent) Get() int { return 3 }

type PointerTested struct{ n int }

func (p *PointerTested) Set() { p.n = 3 }

type PointerSilent struct{ n int }

func (p *PointerSilent) Set() { p.n = 3 }

func GenericTested[K comparable, V any](in map[K]V) int { return len(in) }

func GenericSilent[K comparable, V any](in map[K]V) int { return len(in) }

type BoxTested[T any] struct{ value T }

func (b *BoxTested[T]) Put(value T) { b.value = value }

type BoxSilent[T any] struct{ value T }

func (b *BoxSilent[T]) Put(value T) { b.value = value }

func NamedTested() (n int, err error) {
	n = 4
	return
}

func NamedSilent() (n int, err error) {
	n = 4
	return
}

func VariadicTested(all ...int) (int, bool) { return len(all), true }

func VariadicSilent(all ...int) (int, bool) { return len(all), true }

func UnnamedTested(int, string) func() int { return func() int { return 5 } }

func UnnamedSilent(int, string) func() int { return func() int { return 5 } }

type StartTested struct{ n int }

func (s *StartTested) init() { s.n = 6 }

type StartSilent struct{ n int }

func (s *StartSilent) init() { s.n = 6 }

var tableTested = buildTested()

func buildTested() []int { return []int{1} }

var tableSilent = buildSilent()

func buildSilent() []int { return []int{1} }

func LoopTested(n int) int {
again:
	for {
		if n > 3 {
			break again
		}
		n++
	}
	return n
}

func LoopSilent(n int) int {
again:
	for {
		if n > 3 {
			break again
		}
		n++
	}
	return n
}

func init() { os.Setenv("RECONC_KIND", "tested") }

func init() { sort.Ints(silent) }

var silent = []int{2, 1}
`

const addedGoKindsTest = `package v

import (
	"os"
	"testing"
)

func TestKinds(t *testing.T) {
	var pointer PointerTested
	pointer.Set()
	var box BoxTested[int]
	box.Put(7)
	var start StartTested
	start.init()
	n, _ := NamedTested()
	all, _ := VariadicTested(1, 2)
	for index, passed := range []bool{
		PlainTested() == 2, ImportTested() == "A", ValueTested{}.Get() == 3, pointer.n == 3, GenericTested(map[int]int{1: 1}) == 1, box.value == 7,
		n == 4, all == 2, start.n == 6, len(tableTested) == 1, LoopTested(1) == 4, os.Getenv("RECONC_KIND") == "tested",
	} {
		if !passed {
			t.Fatal(index)
		}
	}
	if give := UnnamedTested(1, ""); give == nil || give() != 5 {
		t.Fatal("unnamed")
	}
}
`

// Every kind of added function gets the same answer, whether a switch or the
// change of its text takes it back.
func TestEveryKindOfAddedGoFunction(t *testing.T) {
	for _, command := range []string{"go test ./...", "go test -c -o t.out . && ./t.out"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, command, files{".gitignore": ".reconc/\nt.out\n", "go.mod": goModule, "v.go": "package v\n"})
			p.write(files{"v.go": addedGoKinds, "v_test.go": addedGoKindsTest})
			p.prove()
			report := p.challenge(Options{Detail: true})
			p.expect(report, challenge.PartlyUnnoticed, "")
			lines, asked, sum := strings.Split(addedGoKinds, "\n"), 0, 0
			for _, part := range report.Detail.Parts {
				sum += part.Lines
				if part.Kind != challenge.PartFunction {
					continue
				}
				asked++
				want := challenge.Noticed
				if strings.Contains(strings.ToLower(lines[part.Start-1]), "silent") {
					want = challenge.PartUnnoticed
				}
				if part.State != want {
					t.Errorf("%s is %s, want %s", part.Place(), part.State, want)
				}
			}
			if want := strings.Count(addedGoKinds, "\nfunc "); asked != want {
				t.Errorf("asked about %d of %d functions: %+v", asked, want, report.Detail.Parts)
			}
			if sum != report.Detail.CodeLines {
				t.Errorf("%d of %d lines have a part", sum, report.Detail.CodeLines)
			}
		})
	}
}

// Nothing can use a declaration without a name. Only the compiler reads it. The
// kinds are in TestNoise.
func TestGoDeclarationsWithoutAName(t *testing.T) {
	const old = "package v\n\ntype Price int\n\nfunc Fee() int { return 1 }\n\nfunc (p Price) String() string { return \"price\" }\n"
	const tests = "package v\n\nimport \"testing\"\n\nfunc TestFee(t *testing.T) {\n\tif Fee() != 2 {\n\t\tt.Fatal()\n\t}\n}\n"
	fee := strings.Replace(old, "return 1", "return 2", 1)
	for _, tc := range []struct {
		name, now string
		want      challenge.Result
	}{
		{"a function", fee + "\nfunc _() {\n\tvar x [1]struct{}\n\t_ = x[Price(0)]\n}\n", challenge.Supported},
		{"a call", fee + "\nvar _ = Fee()\n", challenge.PartlyUnnoticed},
		{"nothing else", old + "\nvar _ interface{ String() string } = (*Price)(nil)\n", challenge.NoCodeChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": old, "v_test.go": "package v\n\nimport \"testing\"\n\nfunc TestFee(t *testing.T) { _ = Fee() }\n"})
			p.write(files{"v.go": tc.now})
			if tc.want != challenge.NoCodeChange {
				p.write(files{"v_test.go": tests})
			}
			p.prove()
			p.expect(p.challenge(Options{}), tc.want, "")
		})
	}
}

// A function that only moved is no added one.
func TestMovedGoFunctions(t *testing.T) {
	const kept = "package v\n\nfunc Fee() int { return 1 }\n\nfunc User() int { return Helper() }\n"
	const helper = "\n// Helper has no test.\nfunc Helper() int { return 9 }\n"
	const tests = "package v\n\nimport \"testing\"\n\nfunc TestFee(t *testing.T) {\n\tif Fee() != 2 {\n\t\tt.Fatal()\n\t}\n}\n"
	for _, tc := range []struct {
		name, moved string
		want        challenge.Result
	}{
		{"as it was", helper, challenge.Supported},
		{"with another body", strings.Replace(helper, "9", "8", 1), challenge.PartlyUnnoticed},
		{"with a new one beside it", helper + "\n//line fee.y:900\nfunc Forgotten() int { return Helper() + limit }\n\nconst limit = 1\n", challenge.PartlyUnnoticed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "go test ./...", files{"go.mod": goModule, "v.go": kept + helper})
			p.write(files{"v.go": strings.Replace(kept, "return 1", "return 2", 1), "helper.go": "package v\n" + tc.moved, "v_test.go": tests})
			p.prove()
			report := p.challenge(Options{})
			p.expect(report, tc.want, "")
			if found := slices.ContainsFunc(report.Detail.Parts, func(part challenge.Part) bool {
				return part.Kind == challenge.PartFunction && part.Function == "Helper"
			}); found != strings.HasPrefix(tc.name, "with another") {
				t.Errorf("%+v", report.Detail.Parts)
			}
		})
	}
}
