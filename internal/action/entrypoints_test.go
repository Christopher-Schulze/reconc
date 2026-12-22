package action

import (
	"crypto/sha256"
	"encoding/hex"
)

func (c *DecisionCache) Lookup(
	evaluator *Evaluator,
	input EvaluationInput,
) (EvaluationResult, bool, CacheReason) {
	return c.lookupIdentity(evaluator.CacheIdentity(input))
}

func (c *DecisionCache) Store(
	evaluator *Evaluator,
	input EvaluationInput,
	result EvaluationResult,
) bool {
	return c.storeIdentity(evaluator.CacheIdentity(input), result)
}

// RequestDigest returns an in-memory correlation digest. It is not a
// persistence identity; persisted selected-value identities require the keyed,
// domain-separated contract owned by action state.
func RequestDigest(request Request) (string, error) {
	body, err := CanonicalRequest(request)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}
