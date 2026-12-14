package localapi

import (
	"context"
	"net/http"

	"github.com/halbritt/cairn/core"
)

var agentLedgerOperations = []OperationSpec{
	bindDestination(OperationSpec{Name: "ledger-item-set", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).SetCampaignLedgerItem),
	bindDestination(OperationSpec{Name: "ledger-get", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).GetCampaignLedger),
	bindDestination(OperationSpec{Name: "ledger-item-history", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).GetCampaignConstraintHistory),
	bindDestination(OperationSpec{Name: "ledger-sync-context", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).SyncCampaignContext),
	bindDestination(OperationSpec{Name: "ledger-publish", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "idempotent"}, (*core.Store).CampaignPublish),
	bindDestination(OperationSpec{Name: "ledger-send", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "idempotent"}, (*core.Store).CampaignSend),
	bindDestination(OperationSpec{Name: "ledger-complete", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "idempotent"}, (*core.Store).CampaignComplete),
	bindDestination(OperationSpec{Name: "ledger-ack", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "idempotent"}, (*core.Store).CampaignAck),
	bindDestination(OperationSpec{Name: "ledger-handoff-check", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).CheckCoordinatorHandoff),
	bindDestination(OperationSpec{Name: "ledger-compaction", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordCoordinatorCompaction),
	bindDestination(OperationSpec{Name: "ledger-handoff", SourceFile: "campaign_ledger.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).HandoffCampaignCoordinator),
	bindOperation(OperationSpec{Name: "ledger-successor-briefing", SourceFile: "campaign_ledger.go", RetryClass: "read"}, campaignSuccessorBriefing),
	bindDestination(OperationSpec{Name: "ledger-delta", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "read"}, (*core.Store).CampaignLedgerDelta),
	bindDestination(OperationSpec{Name: "ledger-delta-ack", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).AckCampaignLedgerDelta),
	bindDestination(OperationSpec{Name: "dispatch-status", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "read"}, (*core.Store).GetDispatchStatus),
	bindDestination(OperationSpec{Name: "documentarian-status", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "read"}, (*core.Store).GetDocumentarianStatus),
	bindDestination(OperationSpec{Name: "documentarian-propose", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).SubmitDocumentarianProposal),
	bindDestination(OperationSpec{Name: "documentarian-claim", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).ClaimDocumentarianDelta),
	bindDestination(OperationSpec{Name: "documentarian-apply", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).ApplyDocumentarianBatch),
	bindDestination(OperationSpec{Name: "documentarian-provider-failure", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).ReportDocumentarianProviderFailure),
	bindDestination(OperationSpec{Name: "documentarian-pulse", SourceFile: "campaign_ledger.go", RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).PulseDocumentarian),
}

func campaignSuccessorBriefing(ctx context.Context, _ *Server, _ *http.Request, c client, req core.CampaignSuccessorBriefingRequest) (core.CampaignSuccessorBriefing, error) {
	out, err := c.store.CampaignSuccessorBriefing(ctx, req, c.destination)
	if err != nil {
		return out, err
	}
	limit := req.Budget
	if limit == 0 {
		limit = core.CampaignSuccessorBriefingMaxBudget
	}
	return out, boundEnvelope(out, limit)
}
