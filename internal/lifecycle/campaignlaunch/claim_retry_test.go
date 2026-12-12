package campaignlaunch

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/halbritt/cairn/core"
)

type interruptedClaim struct {
	*fakeAPI
	requests []core.ClaimCampaignStartLaunchRequest
	err      error
}

func (a *interruptedClaim) Call(_ context.Context, op string, req, resp any) error {
	claim := req.(core.ClaimCampaignStartLaunchRequest)
	a.requests = append(a.requests, claim)
	if len(a.requests) == 1 {
		return a.err
	}
	return errors.New("second call")
}
func TestClaimReusesMutationIDOnlyForUncertainResponse(t *testing.T) {
	for _, err := range []error{io.ErrUnexpectedEOF, io.EOF, &core.Error{Code: "AUTHORITY_DENIED"}} {
		a := &interruptedClaim{err: err}
		_, got := (Client{API: a}).ClaimLaunch(context.Background(), "repo", "start", "lead", "binding", 90)
		if got == nil {
			t.Fatal("dropped failure")
		}
		if core.Code(err) == "AUTHORITY_DENIED" {
			if len(a.requests) != 1 || got != err {
				t.Fatal("retried refusal")
			}
		} else if len(a.requests) != 2 || a.requests[0].RequestID == "" || a.requests[0] != a.requests[1] {
			t.Fatalf("request replay mismatch: %+v", a.requests)
		}
	}
}
