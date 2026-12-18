package autherr

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/everyapi-ai/everyapi-sdk/api"
)

func TestIsLegacyAccountUnauthorizedRecognizesSupportedLegacyAuthMessages(t *testing.T) {
	for _, message := range []string{
		"Unauthorized, invalid access token",
		"无权进行此操作，access token 无效",
		"無權進行此操作，access token 無效",
		"No autorizado, access token no válido",
		"Non autorisé, access token invalide",
		"인증되지 않았습니다. access token이 유효하지 않습니다",
		"認証されていません。access tokenが無効です",
		"Nicht autorisiert, ungültiger access token",
		"auth.access_token_invalid",
	} {
		t.Run(message, func(t *testing.T) {
			err := fmt.Errorf("fetch: %w", &api.EnvelopeError{Message: message})
			if !IsLegacyAccountUnauthorized(err) {
				t.Fatalf("%q not recognized as a legacy auth rejection", message)
			}
			if !IsCredentialRejected(err) {
				t.Fatalf("%q not recognized as a rejected credential", message)
			}
		})
	}
}

func TestIsLegacyAccountUnauthorizedIgnoresOtherFailures(t *testing.T) {
	for name, err := range map[string]error{
		"database envelope":  &api.EnvelopeError{Message: "database error"},
		"business envelope":  &api.EnvelopeError{Message: "Withdrawal amount exceeds the available balance"},
		"access token valid": &api.EnvelopeError{Message: "access token refreshed"},
		"server error":       &api.APIError{StatusCode: http.StatusInternalServerError, Message: "invalid access token"},
		"transport error":    errors.New("dial tcp: connection refused"),
		"nil":                nil,
	} {
		t.Run(name, func(t *testing.T) {
			if IsLegacyAccountUnauthorized(err) {
				t.Fatalf("%v misread as a legacy auth rejection", err)
			}
			if IsCredentialRejected(err) {
				t.Fatalf("%v misread as a rejected credential", err)
			}
		})
	}
}

func TestIsCredentialRejectedAcceptsUnauthorizedStatus(t *testing.T) {
	if !IsCredentialRejected(&api.APIError{StatusCode: http.StatusUnauthorized}) {
		t.Fatal("401 must count as a rejected credential")
	}
}
