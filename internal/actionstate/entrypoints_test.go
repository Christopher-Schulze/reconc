package actionstate

import (
	"fmt"

	"reconc.dev/reconc/internal/action"
)

func CredentialIdentity(key *IdentityKey, label string, value []byte) (string, error) {
	if key == nil || !action.SafeLabel(label) || len(value) == 0 || len(value) > MaxCredentialIdentityBytes {
		return "", fmt.Errorf("credential identity input is invalid")
	}
	return key.Identity(action.DomainCredential, []byte(label), value), nil
}
