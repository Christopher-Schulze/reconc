package shellcommand

import "testing"

func TestRunsSameTests(t *testing.T) {
	for _, test := range []struct {
		command, expected string
		want              bool
	}{
		{"go test ./... -v", "go test ./...", true},
		{"go test -v -race ./...", "go test ./...", true},
		{"go test --count=1 ./...", "go test ./...", true},
		{"go test -count 2 -timeout 5m ./...", "go test ./...", true},
		{"go test ./...", "go test ./... -count=1", false},
		{"go test ./...", "go test -race ./...", false},
		{"go test -v ./... -race", "go test -race ./...", true},
		{"go test ./... -run TestOne", "go test ./...", false},
		{"go test ./... -short", "go test ./...", false},
		{"go test ./... -skip Slow", "go test ./...", false},
		{"go test ./... -tags other", "go test ./...", false},
		{"go test ./... -count=0", "go test ./...", false},
		{"go test ./... -list .", "go test ./...", false},
		{"go test ./... -unknown", "go test ./...", false},
		{"go test ./one", "go test ./...", false},
		{"go vet ./...", "go test ./...", false},
		{"cd app && go test -v ./...", "cd app && go test ./...", true},
		{"cd other && go test -v ./...", "cd app && go test ./...", false},
		{"go test -v ./... || true", "go test ./...", false},
		{"! go test -v ./...", "go test ./...", false},
		{"go test -v ./... &", "go test ./...", false},
		{"go test -v ./... | tail", "go test ./...", false},
		{"GOFLAGS=-run=One go test -v ./...", "go test ./...", false},
		{"go test $FLAGS ./...", "go test ./...", false},
		{"echo go test -v ./...", "go test ./...", false},
		{"pytest -q --tb=short", "pytest", true},
		{"pytest -n4", "pytest", true},
		{"pytest -k one", "pytest", false},
		{"pytest --lf", "pytest", false},
		{"pytest tests/one.py", "pytest", false},
		{"uv run pytest -vv", "uv run pytest", true},
		{"cargo test --release -- --nocapture", "cargo test", true},
		{"cargo test one", "cargo test", false},
		{"cargo test -- one", "cargo test", false},
		{"npm test -- --coverage", "npm test", true},
		{"npm test -- one.test.js", "npm test", false},
		{"npm test -- --testNamePattern=one", "npm test", false},
		{"yarn test --coverage", "yarn test", true},
		{"make test -j8", "make test", true},
		{"make test -n", "make test", false},
		{"sh test.sh one", "sh test.sh", false},
	} {
		if got := RunsSameTests(test.command, test.expected); got != test.want {
			t.Errorf("RunsSameTests(%q, %q) = %t, want %t", test.command, test.expected, got, test.want)
		}
	}
}

func TestGoBuildCheck(t *testing.T) {
	for command, want := range map[string]string{
		"go test ./...": "go vet -nilfunc ./...",
		"go test":       "go vet -nilfunc",
		"cd sub && go test -race -count=1 ./a ./b":     "cd sub && go vet -nilfunc ./a ./b",
		"go test -tags integration ./... -run TestOne": "go vet -nilfunc -tags integration ./...",
		"go test --tags=x -short ./...":                "go vet -nilfunc '--tags=x' ./...",
		"go test './a b'":                              "go vet -nilfunc './a b'",
		"go test -exec run ./...":                      "",
		"go test ./... -args x":                        "",
		"make test":                                    "",
		"go build ./...":                               "",
	} {
		got, derived := GoBuildCheck(command)
		if got != want || derived != (want != "") {
			t.Errorf("GoBuildCheck(%q) = %q, %t; want %q", command, got, derived, want)
		}
	}
}

func TestGoTestOf(t *testing.T) {
	for command, want := range map[string]string{
		"go test ./...": "go test m/a m/b",
		"cd sub && go test -short -tags x ./a ./b": "cd sub && go test -short -tags x m/a m/b",
		"go test -tags='a b' ./...":                "go test '-tags=a b' m/a m/b",
		"go test -run TestA ./...":                 "",
		"go test -race -count 1 -timeout=9m ./...": "go test -race '-count=1' '-timeout=9m' m/a m/b",
		"go test -coverprofile=c.out -v ./...":     "go test -v m/a m/b",
		"make test":                                "",
	} {
		got, limited := GoTestOf(command, []string{"m/a", "m/b"})
		if got != want || limited != (want != "") {
			t.Errorf("GoTestOf(%q) = %q, %t; want %q", command, got, limited, want)
		}
	}
}
