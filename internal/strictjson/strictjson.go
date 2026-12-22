// Package strictjson checks JSON that decides about policy or evidence before
// encoding/json reads it: encoding/json keeps the last of two equal keys, so a
// document could otherwise show one value to a reviewer and another to Reconc.
package strictjson

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
)

// Limits bounds one document. A zero limit is no limit.
type Limits struct {
	Depth int
	Items int
	// ReplaceInvalidText accepts strings with invalid Unicode, which
	// encoding/json replaces with U+FFFD, instead of rejecting the document.
	ReplaceInvalidText bool
}

// Validate requires one well-formed JSON value without duplicate object keys
// inside the limits. It leaves an empty input to the decoder of the caller.
func Validate(data []byte, limits Limits) error {
	decoder := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowInvalidUTF8(limits.ReplaceInvalidText))
	items := 0
	for {
		token, err := decoder.ReadToken()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if limits.Depth > 0 && decoder.StackDepth() > limits.Depth {
			return fmt.Errorf("JSON nesting exceeds %d levels", limits.Depth)
		}
		if token.Kind() != jsontext.KindEndArray && token.Kind() != jsontext.KindEndObject {
			items++
			if limits.Items > 0 && items > limits.Items {
				return fmt.Errorf("JSON contains more than %d aggregate items", limits.Items)
			}
		}
		if decoder.StackDepth() == 0 {
			if len(bytes.TrimSpace(data[decoder.InputOffset():])) != 0 {
				return errors.New("multiple JSON values are not allowed")
			}
			return nil
		}
	}
}

// IsObject reports whether the first value of data is an object.
func IsObject(data []byte) bool {
	return bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("{"))
}

// DuplicateKey returns the repeated key when err reports one, and where the
// second occurrence is as a JSON Pointer.
func DuplicateKey(err error) (key, pointer string, found bool) {
	if !errors.Is(err, jsontext.ErrDuplicateName) {
		return "", "", false
	}
	if syntax, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return syntax.JSONPointer.LastToken(), string(syntax.JSONPointer), true
	}
	return "", "", true
}
