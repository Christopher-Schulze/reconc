package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestUnmarshalDecidesLikeAStrictDecoder(t *testing.T) {
	type target struct {
		Name string            `json:"name"`
		List []int             `json:"list"`
		Map  map[string]string `json:"map"`
		Raw  json.RawMessage   `json:"raw"`
	}
	strict := func(data []byte, value *target) error {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(value); err != nil {
			return err
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return errors.New("trailing")
		}
		return nil
	}
	for _, text := range []string{
		`{}`, `null`, ` {"name":"a"} ` + "\n", `{"NAME":"case"}`, `{"name":"a","name":"b"}`, `{"name":"\ud800"}`, "{\"name\":\"\xff\"}",
		`{"list":[1,2]}`, `{"list":["x"]}`, `{"list":null,"map":{"b":"1","a":"2"},"raw":{ "x" : 1 }}`, `{"other":1}`, `{"map":{"free":"key"}}`,
		`{} {}`, `{}x`, `{"name":"a"`, ``, ` `, `[]`, `{"name":1}`, `{"list":[1.5]}`,
	} {
		var want, got target
		wantErr, err := strict([]byte(text), &want), Unmarshal([]byte(text), &got)
		if (err == nil) != (wantErr == nil) {
			t.Errorf("%q: %v, want %v", text, err, wantErr)
		}
		if wantErr != nil && wantErr.Error() == "trailing" && !strings.Contains(err.Error(), "trailing") {
			t.Errorf("%q: %v does not name the trailing data", text, err)
		}
		left, _ := json.Marshal(want)
		right, _ := json.Marshal(got)
		if err == nil && !bytes.Equal(left, right) {
			t.Errorf("%q: %s, want %s", text, right, left)
		}
	}
}
