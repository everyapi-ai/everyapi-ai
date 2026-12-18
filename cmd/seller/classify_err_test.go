package seller

import (
	"errors"
	"net/http"
	"testing"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-sdk/api"
)

// TestClassifySellerErrMapsOnlyRejectedCredentials pins that only a rejected credential reads as an expired session; any other envelope failure (eligibility, caps, a database error) surfaces verbatim.
func TestClassifySellerErrMapsOnlyRejectedCredentials(t *testing.T) {
	expired := i18n.T("auth.session_expired")
	for name, err := range map[string]error{
		"401":                     &api.APIError{StatusCode: http.StatusUnauthorized},
		"legacy invalid envelope": &api.EnvelopeError{Message: "Unauthorized, invalid access token"},
	} {
		if got := classifySellerErr(err); got == nil || got.Error() != expired {
			t.Errorf("%s: classifySellerErr = %v, want session expired", name, got)
		}
	}
	for name, err := range map[string]error{
		"database envelope": &api.EnvelopeError{Message: "database error"},
		"business envelope": &api.EnvelopeError{Message: "seller cap reached"},
		"server error":      &api.APIError{StatusCode: http.StatusBadGateway},
	} {
		got := classifySellerErr(err)
		if !errors.Is(got, err) {
			t.Errorf("%s: classifySellerErr = %v, want the original error", name, got)
		}
	}
}
