package jsonhash

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestSHA256EqualsTheDigestOfMarshal(t *testing.T) {
	type nested struct {
		Text  string            `json:"text,omitempty"`
		Map   map[string]uint64 `json:"map"`
		Raw   json.RawMessage   `json:"raw,omitempty"`
		Time  time.Time         `json:"time,omitzero"`
		List  []string          `json:"list"`
		Bytes []byte            `json:"bytes"`
	}
	large := map[string]string{}
	for index := range 5000 {
		large[strings.Repeat("k", index%90)+string(rune('a'+index%26))+strings.Repeat("9", index%7)] = strings.Repeat("<&>\u2028\xff\"\\\n", index%40)
	}
	for name, value := range map[string]any{
		"null": nil, "empty": struct{}{}, "scalar": 1.5, "long string": strings.Repeat("a<b", 100_000),
		"nested": nested{Text: "x\u2029y", Map: map[string]uint64{"b": math.MaxUint64, "a": 0}, Raw: json.RawMessage(` { "z" : [1, 2] , "a":"<" } `), Bytes: []byte("abc"), Time: time.Unix(1, 5).UTC()},
		"large":  large,
		"list":   []any{map[string]any{"b": 1, "a": []any{nil, true, json.Number("1e3")}}, large},
	} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		want := sha256.Sum256(body)
		got, err := SHA256(value)
		if err != nil || got != hex.EncodeToString(want[:]) {
			t.Errorf("%s: %s, %v; want the digest of the marshalled bytes", name, got, err)
		}
	}
	_, wantErr := json.Marshal(math.Inf(1))
	if _, err := SHA256(math.Inf(1)); err == nil || err.Error() != wantErr.Error() {
		t.Errorf("error %v, want %v", err, wantErr)
	}
}
