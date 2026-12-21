package shared

import (
	"errors"
	"testing"

	"connie/internal/serverapi"
)

func TestClaimOutcomeDistinguishesPreflightAndUncertainDelivery(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&ClaimNotSent{Cause: &serverapi.HTTPError{Status: 404, Code: "not_found"}}, "not_sent"},
		{&serverapi.HTTPError{Status: 409, Code: "conflict"}, "rejected"},
		{&serverapi.HTTPError{Status: 403}, "unknown"},
		{errors.New("connection lost"), "unknown"},
	} {
		if got := ClaimOutcome(c.err); got != c.want {
			t.Fatalf("outcome %q, want %q", got, c.want)
		}
	}
}
