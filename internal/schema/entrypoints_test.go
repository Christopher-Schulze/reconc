package schema

// DefaultURL returns the registered, format-versioned schema identity.
func DefaultURL(artifact Artifact) string {
	contract, ok := CurrentContract(artifact)
	if !ok {
		return ""
	}
	return contract.DefaultURL
}
