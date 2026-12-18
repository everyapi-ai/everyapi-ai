// Package autherr classifies gateway errors that mean the stored credential was rejected, for commands that must tell "sign in again" apart from an account request that merely failed.
package autherr

import (
	"errors"
	"strings"

	"github.com/everyapi-ai/everyapi-sdk/api"
)

// IsLegacyAccountUnauthorized is intentionally narrower than api.IsUnauthorized: it recognizes only the HTTP-200 envelope rejection old gateways sent for an invalid access token without code:"unauthorized". Any other envelope failure (a database error, a business-rule refusal) is not a credential problem and must not be reported as an expired session. Keep the SDK predicate exact so unrelated callers never make control-flow decisions from localized business-error text.
func IsLegacyAccountUnauthorized(err error) bool {
	var envelopeError *api.EnvelopeError
	if !errors.As(err, &envelopeError) {
		return false
	}
	message := strings.ToLower(envelopeError.Message)
	message = strings.NewReplacer("_", " ", ".", " ", "-", " ").Replace(message)
	if !strings.Contains(message, "access token") {
		return false
	}
	for _, invalid := range []string{
		"invalid", "not valid", "invalide", "inválido", "no válido", "ungültig",
		"无效", "無效", "無効", "유효하지",
	} {
		if strings.Contains(message, invalid) {
			return true
		}
	}
	return false
}

// IsCredentialRejected reports whether err means the gateway rejected the stored credential: an HTTP 401 (or the envelope code:"unauthorized" the SDK promotes to one) or the legacy invalid-access-token envelope.
func IsCredentialRejected(err error) bool {
	return api.IsUnauthorized(err) || IsLegacyAccountUnauthorized(err)
}
