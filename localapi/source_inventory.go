package localapi

import (
	"context"
	"net/http"

	"github.com/halbritt/cairn/core"
)

var sourceInventoryOperations = []OperationSpec{
	bindOperation(OperationSpec{Name: "index-refs", SourceFile: "source_inventory.go", RemoteAllowed: true, RetryClass: "request-id"}, func(ctx context.Context, s *Server, _ *http.Request, c client, req core.CompileRequest) (core.IndexRefsResult, error) {
		if err := s.checkExpansionReader(req, c.destination); err != nil {
			return core.IndexRefsResult{}, err
		}
		return c.store.IndexRefs(ctx, req, c.destination)
	}),
	bindDestination(OperationSpec{Name: "source-retain", SourceFile: "source_inventory.go", RemoteAllowed: false, RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).RetainSource),
	bindDestination(OperationSpec{Name: "source-list", SourceFile: "source_inventory.go", RemoteAllowed: false, RemoteSessionAllowed: true, RetryClass: "read"}, (*core.Store).ListSources),
	bindDestination(OperationSpec{Name: "source-drop", SourceFile: "source_inventory.go", RemoteAllowed: false, RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).DropSource),
	bindDestination(OperationSpec{Name: "source-emitted", SourceFile: "source_inventory.go", RemoteAllowed: false, RemoteSessionAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordEmittedSources),
}
