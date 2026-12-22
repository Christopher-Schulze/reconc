package strictjson

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	bounded := Limits{Depth: 3, Items: 4}
	for _, test := range []struct {
		name, body, want string
		limits           Limits
	}{
		{name: "object", body: ` {"a":[1,{"b":null}]} ` + "\n"},
		{name: "empty input is left to the decoder", body: " "},
		{name: "same key in different objects", body: `[{"a":1},{"a":2}]`},
		{name: "duplicate key", body: `{"a":1,"a":2}`, want: "duplicate"},
		{name: "escaped duplicate key", body: `{"a":{"event":1,"\u0065vent":2}}`, want: "duplicate"},
		{name: "second value", body: `{} {}`, want: "multiple JSON values"},
		{name: "trailing garbage", body: `{}]`, want: "multiple JSON values"},
		{name: "truncated", body: `{"a":[1`, want: "unexpected EOF"},
		{name: "invalid text", body: "\"\xff\"", want: "UTF-8"},
		{name: "invalid text allowed", body: "\"\xff\"", limits: Limits{ReplaceInvalidText: true}},
		{name: "at both limits", body: `[[[1]]]`, limits: bounded},
		{name: "too deep", body: `[[[[]]]]`, limits: bounded, want: "exceeds 3 levels"},
		{name: "too many items", body: `[1,2,3,4]`, limits: bounded, want: "more than 4 aggregate items"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := Validate([]byte(test.body), test.limits)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Validate(%q) = %v, want %q", test.body, err, test.want)
			}
		})
	}
}

func TestDuplicateKeyNamesKeyAndPlace(t *testing.T) {
	key, pointer, found := DuplicateKey(Validate([]byte(`{"items":[{"id":1,"id":2}]}`), Limits{}))
	if !found || key != "id" || pointer != "/items/0/id" {
		t.Fatalf("DuplicateKey = %q %q %t", key, pointer, found)
	}
	if _, _, found := DuplicateKey(Validate([]byte(`{`), Limits{})); found {
		t.Fatal("a truncated document was reported as a duplicate key")
	}
}
