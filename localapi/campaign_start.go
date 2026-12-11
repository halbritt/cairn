package localapi

import "github.com/halbritt/cairn/core"

// Operator staffing profile writes (campaign-staffing-set) are structurally
// absent from localapi and live in cmd/cairn/operator_operations.go.
var campaignStartOperations = []OperationSpec{
	bindStore(OperationSpec{Name: "campaign-staffing-get", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).CampaignStaffingProfile),
	bindDestination(OperationSpec{Name: "campaign-start-preview", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).PreviewCampaignStaffingFromStore),
}
