package localapi

import "github.com/halbritt/cairn/core"

// Operator staffing profile writes (campaign-staffing-set) are structurally
// absent from localapi and live in cmd/cairn/operator_operations.go.
var campaignStartOperations = []OperationSpec{
	bindStore(OperationSpec{Name: "campaign-staffing-get", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).CampaignStaffingProfile),
	bindDestination(OperationSpec{Name: "campaign-start-preview", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).PreviewCampaignStartFromStore),
	bindDestination(OperationSpec{Name: "campaign-start-create", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).StartCampaignFromStore),
	bindDestination(OperationSpec{Name: "campaign-start-accept", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).AcceptCampaignStart),
	bindDestination(OperationSpec{Name: "campaign-start-get", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).GetCampaignStart),
	bindDestination(OperationSpec{Name: "campaign-start-list", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).ListCampaignStarts),
	bindDestination(OperationSpec{Name: "campaign-start-retry", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RetryCampaignStartFromStore),
	bindDestination(OperationSpec{Name: "campaign-start-result", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).ReportCampaignStartResult),
	bindDestination(OperationSpec{Name: "campaign-start-cancel", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).CancelCampaignStart),
	bindDestination(OperationSpec{Name: "campaign-start-reconcile", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).ReconcileCampaignStart),
	bindDestination(OperationSpec{Name: "campaign-start-capacity", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).CampaignStartCapacity),
	bindDestination(OperationSpec{Name: "campaign-launch-list", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).ListCampaignStartLaunches),
	bindDestination(OperationSpec{Name: "campaign-launch-claim", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).ClaimCampaignStartLaunch),
	bindDestination(OperationSpec{Name: "campaign-launch-renew", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RenewCampaignStartLaunch),
	bindDestination(OperationSpec{Name: "campaign-launch-bind", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).BindCampaignStartRole),
	bindDestination(OperationSpec{Name: "campaign-launch-fail", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).FailCampaignStartRole),
	bindDestination(OperationSpec{Name: "campaign-launcher-register", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RegisterCampaignLauncher),
	bindDestination(OperationSpec{Name: "campaign-launcher-heartbeat", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "idempotent"}, (*core.Store).HeartbeatCampaignLauncher),
	bindDestination(OperationSpec{Name: "campaign-launcher-health", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).ChangeCampaignLauncherHealth),
	bindDestination(OperationSpec{Name: "campaign-launcher-list", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).CampaignLaunchers),
}
