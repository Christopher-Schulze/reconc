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
		{"npm run test", "npm test", true},
		{"npm run-script test -- --ci", "npm test", true},
		{"npm t", "npm run test", true},
		{"npm --silent test", "npm test", true},
		{"npm run -s test", "npm test", true},
		{"npm run test --workspaces", "npm test --workspaces", true},
		{"npm run test --workspaces", "npm test", false},
		{"npm --prefix web test", "npm test", false},
		{"npm run test:unit", "npm test", false},
		{"npm run build test", "npm test", false},
		{"npm test", "pnpm test", false},
		{"pnpm run test", "pnpm test", true},
		{"pnpm -r test", "pnpm test", false},
		{"yarn run test", "yarn test", true},
		{"bun test", "bun run test", false},
		{"bun run test", "bun test", false},
		{"make -j4 test", "make test", true},
		{"make -j 4 test", "make test", true},
		{"make -j test", "make test", true},
		{"make --jobs=2 -s test", "make test", true},
		{"make -n test", "make test", false},
		{"make -C sub test", "make test", false},
		{"make lint test", "make test", false},
		{"make test -j lint", "make test", false},
		{"make test", "make -s test", false},
		{"cargo t --release", "cargo test", true},
		{"cargo --locked test", "cargo test", true},
		{"cargo +nightly test", "cargo test", false},
		{"mvn -q -B test", "mvn test", true},
		{"mvn clean verify", "mvn verify", true},
		{"mvn -DskipTests verify", "mvn verify", false},
		{"mvn -Dtest=One test", "mvn test", false},
		{"./gradlew --no-daemon clean check", "./gradlew check", true},
		{"./gradlew check --tests One", "./gradlew check", false},
		{"./gradlew clean", "./gradlew check", false},
		{"gradle build --quiet", "gradle build", true},
		{"go -C sub test ./...", "go test ./...", false},
		{"python -v -m pytest", "python -m pytest", false},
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
		"go test ./a && go test ./b":                   "",
		"make test; go test ./b":                       "",
		"pytest && go test ./b":                        "",
		"cd test && go vet ./... && go test ./b":       "cd test && go vet ./... && go vet -nilfunc ./b",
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
		"go test -run TestA ./...":                 "go test -run TestA m/a m/b",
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

func TestWithTestOptions(t *testing.T) {
	for command, want := range map[string]string{
		"go test ./...":                    "go test -failfast ./...",
		"cd a && CGO_ENABLED=0 go test":    "cd a && CGO_ENABLED=0 go test -failfast",
		"go test ./a; go test ./b -args x": "go test ./a; go test -failfast ./b -args x",
		"go test $PACKAGES":                "go test -failfast $PACKAGES",
		"go test -C sub ./...":             "go test -C sub -failfast ./...",
		"go test -C=sub ./...":             "go test -C=sub -failfast ./...",
		"pytest tests -q":                  "pytest -k 'a or b' tests -q",
		"A=1 .venv/bin/python -m pytest":   "A=1 .venv/bin/python -m pytest -k 'a or b'",
		"/opt/bin/python3.12 -m pytest -q": "/opt/bin/python3.12 -m pytest -k 'a or b' -q",
		"uv run pytest":                    "uv run pytest -k 'a or b'",
		"go test ./... > log":              "",
		"pytest | tee log":                 "",
		"make test":                        "",
		"npm test":                         "",
	} {
		got, direct := WithTestOptions(command, []string{"-failfast"}, []string{"-k", "a or b"})
		if got != want || direct != (want != "") {
			t.Errorf("WithTestOptions(%q) = %q, %t; want %q", command, got, direct, want)
		}
	}
}

func TestCargoBuildCheck(t *testing.T) {
	for command, want := range map[string]string{
		"cargo test": "cargo check --quiet --tests",
		"cd a && cargo test --workspace --features 'a b' -- --nocapture": "cd a && cargo check --quiet --tests --workspace --features 'a b'",
		"cargo nextest run -p one --cargo-profile ci":                    "cargo check --quiet --tests -p one --profile ci",
		"cargo test --test one name":                                     "cargo check --quiet --tests",
		"cargo build":                                                    "",
		"cargo test -p a && cargo test -p b":                             "",
		"make test":                                                      "",
	} {
		got, derived := CargoBuildCheck(command)
		if got != want || derived != (want != "") {
			t.Errorf("CargoBuildCheck(%q) = %q, %t; want %q", command, got, derived, want)
		}
	}
}
