package localapi

import "github.com/halbritt/cairn/core"

var campaignStartOperations = []OperationSpec{
	bindStore(OperationSpec{Name: "campaign-staffing-get", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).CampaignStaffingProfile),
	bindStore(OperationSpec{Name: "campaign-staffing-set", SourceFile: "campaign_start.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).SetCampaignStaffingProfile),
	bindDestination(OperationSpec{Name: "campaign-start-preview", SourceFile: "campaign_start.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).PreviewCampaignStaffingFromStore),
}
