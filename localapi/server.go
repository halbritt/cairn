// Package localapi exposes scoped memory access to authenticated local hosts.
// Operator authority mutations and process execution are deliberately absent.
package localapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/buildinfo"
	"github.com/halbritt/cairn/internal/jsontext"
	"github.com/halbritt/cairn/internal/refusal"
	"github.com/jackc/pgx/v5/pgconn"
)

type Identity struct {
	TokenSHA256      string `json:"token_sha256"`
	Principal        string `json:"principal"`
	Repo             string `json:"repo"`
	Role             string `json:"role"`
	Destination      string `json:"destination"`
	Remote           bool   `json:"remote,omitempty"`
	MachineID        string `json:"machine_id,omitempty"`
	CampaignLauncher bool   `json:"campaign_launcher,omitempty"`
}
type client struct {
	store       *core.Store
	remote      bool
	role        string
	principal   string
	machineID   string
	destination core.Destination
	// sourceOpening is the profile's receipt-binding state as configured at start;
	// the version declaration reads it here because an agent-session view of the
	// store is a different principal.
	sourceOpening        bool
	indexedSemanticQuery bool
}
type expansionReader struct {
	repo        string
	destination core.Destination
}
type Server struct {
	clients  map[[32]byte]client
	readers  map[string]expansionReader
	machines map[string]string
	// obs is the volatile client observation registry, created on first use so a
	// Server never depends on it for startup. Tests may set it before serving.
	obs         *observer
	observeOnce sync.Once
	refusals    *refusalTracker
	refusalOnce sync.Once
	routeMux    *http.ServeMux
	muxOnce     sync.Once
}

func (s *Server) refusalCounters() *refusalTracker {
	s.refusalOnce.Do(func() {
		if s.refusals == nil {
			s.refusals = newRefusalTracker()
		}
	})
	return s.refusals
}

// RefusalStats returns the volatile per-process refusal counts for one authenticated principal.
func (s *Server) RefusalStats(principal, machineID string, req RefusalStatsRequest) (RefusalStatsResponse, error) {
	return s.refusalCounters().view(principal, machineID, req)
}

func (s *Server) recordRefusal(principal, machineID, operation, code string, status int, cause string) {
	s.refusalCounters().record(principal, machineID, operation, code, status)
	logRefusal(os.Stderr, operation, code, status, cause)
}

func (s *Server) mux() *http.ServeMux {
	s.muxOnce.Do(func() {
		s.routeMux = s.NewHandler()
	})
	return s.routeMux
}

func (s *Server) observation() *observer {
	s.observeOnce.Do(func() {
		if s.obs == nil {
			s.obs = newObserver()
		}
	})
	return s.obs
}

func New(ctx context.Context, dsn string, identities []Identity, options ...Option) (*Server, error) {
	return NewWithSemanticRanker(ctx, dsn, identities, nil, options...)
}

func NewWithSemanticRanker(ctx context.Context, dsn string, identities []Identity, ranker core.SemanticRanker, options ...Option) (*Server, error) {
	return newWithSemantic(ctx, dsn, identities, ranker, nil, options)
}

func NewWithSemanticRetriever(ctx context.Context, dsn string, identities []Identity, retrieve core.SemanticRetriever, options ...Option) (*Server, error) {
	return newWithSemantic(ctx, dsn, identities, nil, retrieve, options)
}

func newWithSemantic(ctx context.Context, dsn string, identities []Identity, ranker core.SemanticRanker, retrieve core.SemanticRetriever, options []Option) (*Server, error) {
	if err := ValidateIdentities(identities); err != nil {
		return nil, err
	}
	var configured serverOptions
	for _, option := range options {
		option(&configured)
	}
	if err := configured.validate(identities); err != nil {
		return nil, err
	}
	s := &Server{clients: map[[32]byte]client{}, readers: map[string]expansionReader{}, machines: map[string]string{}}
	fail := func(err error) (*Server, error) { s.Close(); return nil, err }
	for _, identity := range identities {
		digest, _ := hex.DecodeString(identity.TokenSHA256)
		key := [32]byte(digest)
		channel := core.Channel{Principal: identity.Principal, Repo: identity.Repo, Instrumented: identity.Role == "observer", CampaignLauncher: identity.CampaignLauncher, SourceOpeningBinding: configured.sourceOpening[identity.Principal], CampaignConstraintsOff: configured.campaignConstraintsOff}
		var store *core.Store
		var err error
		if retrieve != nil {
			store, err = core.OpenWithSemanticRetriever(ctx, dsn, channel, retrieve)
		} else {
			store, err = core.OpenWithSemanticRanker(ctx, dsn, channel, ranker)
		}
		if err != nil {
			return fail(err)
		}
		s.clients[key] = client{store: store, destination: core.Destination{Name: identity.Destination, AllowLocal: identity.Destination == "local"}, remote: identity.Remote, role: identity.Role, principal: identity.Principal, machineID: identity.MachineID, sourceOpening: channel.SourceOpeningBinding, indexedSemanticQuery: retrieve != nil}
		if identity.Role == "agent" {
			s.readers[identity.Principal] = expansionReader{identity.Repo, s.clients[key].destination}
		}
		s.machines[identity.Principal] = identity.MachineID
	}
	return s, nil
}
func (s *Server) Close() {
	for _, c := range s.clients {
		c.store.Close()
	}
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.serveHTTP(w, r, false) }

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request, remoteOnly bool) {
	w.Header().Set("Content-Type", "application/json")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) > 512 {
		writeError(w, 401, "AUTHORITY_DENIED", "authentication required")
		return
	}
	c, ok := s.clients[sha256.Sum256([]byte(token))]
	if !ok {
		writeError(w, 401, "AUTHORITY_DENIED", "authentication required")
		return
	}
	opSpec, hasOp := LookupOperation(strings.TrimPrefix(r.URL.Path, "/v1/"))
	noteKnownOpRefusal := func(code string, status int) {
		if hasOp {
			s.recordRefusal(c.principal, c.machineID, opSpec.Name, code, status, "")
		}
	}
	if remoteOnly && !c.remote {
		noteKnownOpRefusal("AUTHORITY_DENIED", 403)
		writeError(w, 403, "AUTHORITY_DENIED", "network API requires a remote machine profile")
		return
	}
	remoteSession := r.Header.Get("Cairn-Agent-ID") != "" && r.Header.Get("Cairn-Execution-ID") != ""
	if c.remote && (!hasOp || !(opSpec.RemoteAllowed || (opSpec.RemoteSessionAllowed && remoteSession)) || (c.role != "agent" && !opSpec.RemoteObserverAllowed)) {
		noteKnownOpRefusal("AUTHORITY_DENIED", 403)
		writeError(w, 403, "AUTHORITY_DENIED", "operation is unavailable to remote machine profiles")
		return
	}
	if r.Method != "POST" {
		noteKnownOpRefusal("INVALID_REQUEST", 405)
		writeError(w, 405, "INVALID_REQUEST", "use POST with JSON")
		return
	}
	// Record the declaration of this authenticated contact before protocol
	// admission, so a refused request is still diagnosable. Observation never
	// reads the body, fails, retries or changes how the request is handled; the
	// inspection routes are excluded so that listing does not refresh anything.
	if r.URL.Path != "/v1/clients" && r.URL.Path != "/v1/refusal-stats" {
		s.observation().observe(c.principal, c.machineID, r.Header.Values(ClientDiagnosticsHeader))
	}
	if !admitProtocol(w, r, remoteOnly, noteKnownOpRefusal) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	base := c.store
	ref := core.AgentSessionRef{AgentID: r.Header.Get("Cairn-Agent-ID"), ExecutionID: r.Header.Get("Cairn-Execution-ID")}
	if len(r.Header.Values("Cairn-Agent-ID")) > 0 || len(r.Header.Values("Cairn-Execution-ID")) > 0 {
		if strings.HasPrefix(r.URL.Path, "/v1/agent-") {
			noteKnownOpRefusal("INVALID_REQUEST", 400)
			writeError(w, 400, "INVALID_REQUEST", "session directory operations use the base profile and explicit request fields")
			return
		}
		store, err := c.store.ForAgentSession(ref, c.destination)
		if err != nil {
			noteKnownOpRefusal(core.Code(err), 400)
			writeError(w, 400, core.Code(err), err.Error())
			return
		}
		c.store = store
	}
	if values := r.Header.Values(WriterHeader); len(values) > 0 {
		// A bound session is already the writer; the two are never combined.
		writer, err := decodeWriter(values[0])
		if err == nil && (len(values) != 1 || c.store != base) {
			err = &core.Error{Code: "INVALID_REQUEST", Message: "send one " + WriterHeader + " header and no session headers"}
		}
		var store *core.Store
		if err == nil {
			store, err = c.store.ForWriter(writer)
		}
		if err != nil {
			noteKnownOpRefusal(core.Code(err), 400)
			writeError(w, 400, core.Code(err), err.Error())
			return
		}
		c.store = store
	}
	spec, ok := LookupOperationByPath(r.URL.Path)
	if !ok || r.Method != spec.Method {
		writeError(w, 404, "NOT_FOUND", "unknown endpoint")
		return
	}
	s.mux().ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientContextKey{}, c)))
}

func (s *Server) serveOperation(w http.ResponseWriter, r *http.Request, c client, spec OperationSpec) {
	if spec.RequiresLocalDestination && !c.destination.AllowLocal {
		s.recordRefusal(c.principal, c.machineID, spec.Name, "AUTHORITY_DENIED", 403, "")
		writeError(w, 403, "AUTHORITY_DENIED", spec.LocalDestinationMessage)
		return
	}
	spec.serve(s, w, r, c)
}

var serverOperations = []OperationSpec{
	bindOperation(OperationSpec{Name: "version", SourceFile: "server.go", RemoteAllowed: true, RemoteObserverAllowed: true, RetryClass: "read"}, func(_ context.Context, _ *Server, _ *http.Request, c client, _ struct{}) (VersionResponse, error) {
		return VersionResponse{QueryInputCapabilities: &QueryInputCapabilities{Schema: QueryInputCapabilitiesSchema, IndexedSemanticQueryV1: c.indexedSemanticQuery}, PreviewCapabilities: &PreviewCapabilities{Schema: PreviewCapabilitiesSchema, EntitiesOmitted: true}, VersionInfo: VersionInfo{Info: buildinfo.Read(), Protocol: &Protocol}, RetrievalCapabilities: CurrentRetrievalCapabilities(), InspectionCapabilities: CurrentInspectionCapabilities(), RecallWindowCapabilities: CurrentRecallWindowCapabilities(),
			SourceOpeningCapabilities: &SourceOpeningCapabilities{Schema: SourceOpeningCapabilitiesSchema, ReaderGuard: true, ReceiptBinding: c.sourceOpening},
			WriteCapabilities:         CurrentWriteCapabilities()}, nil
	}),
	// A principal-scoped read of this process's volatile observations. The
	// caller's own principal and machine come from its authenticated profile.
	bindOperation(OperationSpec{Name: "clients", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "read"}, func(_ context.Context, s *Server, _ *http.Request, c client, req ClientsRequest) (ClientsResponse, error) {
		return s.observation().view(c.principal, c.machineID, req)
	}),
	bindOperation(OperationSpec{Name: "refusal-stats", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "read"}, func(_ context.Context, s *Server, _ *http.Request, c client, req RefusalStatsRequest) (RefusalStatsResponse, error) {
		return s.RefusalStats(c.principal, c.machineID, req)
	}),
	bindDestination(OperationSpec{Name: "create", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "request-id"}, (*core.Store).CreateForDestination),
	bindDestination(OperationSpec{Name: "edit", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "request-id"}, (*core.Store).EditForDestination),
	bindDestination(OperationSpec{Name: "revise", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "request-id"}, (*core.Store).ReviseRouted),
	bindDestination(OperationSpec{Name: "append", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "request-id"}, (*core.Store).AppendRouted),
	bindDestination(OperationSpec{Name: "replace", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 1024 * 1024, RetryClass: "request-id"}, (*core.Store).ReplaceRouted),
	bindDestination(OperationSpec{Name: "set-sections", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 1024 * 1024, RetryClass: "request-id"}, (*core.Store).SetSectionsRouted),
	bindDestination(OperationSpec{Name: "cite", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).CiteRouted),
	// The lifecycle write for a workstream checkpoint. Campaign curation never
	// applies to it; see core.SaveWorkstreamCheckpoint.
	bindDestination(OperationSpec{Name: "workstream-checkpoint", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 512 * 1024, RetryClass: "request-id"}, (*core.Store).SaveWorkstreamCheckpoint),
	bindDestination(OperationSpec{Name: "delete", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).DeleteForDestination),
	bindOperation(OperationSpec{Name: "supersede", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req core.SupersedeRequest) (core.Supersession, error) {
		if req.GrantID != "" {
			return core.Supersession{}, &core.Error{Code: "AUTHORITY_DENIED", Message: "authority mutations require the operator CLI"}
		}
		return c.store.SupersedeForDestination(ctx, req, c.destination)
	}),
	bindOperation(OperationSpec{Name: "preview-retract", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "impact inspection requires a local profile", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req recordRequest) (core.RetractionPreview, error) {
		return c.store.PreviewRetraction(ctx, req.RecordID)
	}),
	bindOperation(OperationSpec{Name: "supersession", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "supersession inspection requires a local profile", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req recordRequest) (core.Supersession, error) {
		return c.store.Supersession(ctx, req.RecordID)
	}),
	bindOperation(OperationSpec{Name: "index", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, func(ctx context.Context, s *Server, _ *http.Request, c client, req core.CompileRequest) (core.IndexResult, error) {
		if err := s.checkExpansionReader(req, c.destination); err != nil {
			return core.IndexResult{}, err
		}
		return c.store.Index(ctx, req, c.destination)
	}),
	bindOperation(OperationSpec{Name: "expand", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, func(ctx context.Context, _ *Server, r *http.Request, c client, req core.ExpandRequest) (core.Expansion, error) {
		accepts, err := acceptsSourceOpening(r.Header)
		if err != nil {
			return core.Expansion{}, err
		}
		return c.store.ExpandForReader(ctx, req, c.destination, accepts)
	}),
	bindDestination(OperationSpec{Name: "expand-evidence", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).ExpandEvidence),
	bindOperation(OperationSpec{Name: "compile", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, func(ctx context.Context, s *Server, _ *http.Request, c client, req core.CompileRequest) (core.Package, error) {
		if err := s.checkExpansionReader(req, c.destination); err != nil {
			return core.Package{}, err
		}
		return c.store.Compile(ctx, req, c.destination)
	}),
	bindOperation(OperationSpec{Name: "explain-page", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: 4096, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req core.ExplainPageRequest) (core.ExplanationPage, error) {
		page, err := c.store.ExplainPageForDestination(ctx, req, c.destination)
		if err != nil {
			return core.ExplanationPage{}, err
		}
		if err = boundEnvelope(page, 32*1024); err != nil {
			return core.ExplanationPage{}, err
		}
		return page, nil
	}),
	bindOperation(OperationSpec{Name: "recompile", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req core.RecompileRequest) (struct {
		Historical bool         `json:"historical"`
		Package    core.Package `json:"package"`
	}, error) {
		pkg, err := c.store.RecompileForDestination(ctx, req, c.destination)
		return struct {
			Historical bool         `json:"historical"`
			Package    core.Package `json:"package"`
		}{true, pkg}, err
	}),
	bindDestination(OperationSpec{Name: "run-index", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).RunIndex),
	bindDestination(OperationSpec{Name: "run-package", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).RunPackage),
	bindStore(OperationSpec{Name: "usage", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordUsage),
	bindStore(OperationSpec{Name: "usage-coverage", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordUsageCoverage),
	bindStore(OperationSpec{Name: "recall-observation", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordRecallObservation),
	bindStore(OperationSpec{Name: "capture-observation", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordCaptureObservation),
	bindStore(OperationSpec{Name: "landing-notice", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RecordLandingNotice),
	bindStore(OperationSpec{Name: "delivery-observation", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "request-id"}, (*core.Store).RecordDeliveryObservation),
	bindStore(OperationSpec{Name: "capture-observations", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "capture observation history requires a local profile", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).CaptureObservations),
	bindStore(OperationSpec{Name: "evidence-impact", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "evidence impact inspection requires a local profile", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).InspectEvidenceImpact),
	bindStore(OperationSpec{Name: "check-evidence", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "evidence inspection requires a local profile", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).CheckEvidence),
	bindStore(OperationSpec{Name: "evidence", SourceFile: "server.go", RemoteAllowed: true, RequestBodyLimit: MaxRequestBodyLimit, RetryClass: "request-id"}, (*core.Store).CaptureEvidence),
	bindStore(OperationSpec{Name: "spawn", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RecordSpawn),
	bindStore(OperationSpec{Name: "terminal", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RecordTerminal),
	bindStore(OperationSpec{Name: "task-state", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).ObserveTask),
	bindOperation(OperationSpec{Name: "run-status", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req struct {
		ReceiptID string `json:"receipt_id"`
	}) (core.RunStatus, error) {
		return c.store.RunStatus(ctx, req.ReceiptID)
	}),
	bindOperation(OperationSpec{Name: "claim-run", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "no-key"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req struct {
		ReceiptID string `json:"receipt_id"`
	}) (struct{}, error) {
		return struct{}{}, c.store.ClaimRun(ctx, req.ReceiptID)
	}),
	bindStore(OperationSpec{Name: "bind-run", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).BindRun),
	bindStore(OperationSpec{Name: "link-run-retrieval", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).LinkRunRetrieval),
	bindStore(OperationSpec{Name: "register-context", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RegisterManagedContext),
	bindStore(OperationSpec{Name: "delivery", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RecordDelivery),
	bindStore(OperationSpec{Name: "outcome", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).RecordOutcome),
	bindDestination(OperationSpec{Name: "assess-run", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "request-id"}, (*core.Store).AssessRunForDestination),
	bindOperation(OperationSpec{Name: "assessments", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req struct {
		ReceiptID string `json:"receipt_id"`
	}) ([]core.Assessment, error) {
		return c.store.AssessmentHistory(ctx, req.ReceiptID, c.destination)
	}),
	bindOperation(OperationSpec{Name: "assessments-page", SourceFile: "server.go", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req struct {
		ReceiptID    string `json:"receipt_id"`
		AfterVersion int    `json:"after_version"`
		Limit        int    `json:"limit"`
	}) (core.AssessmentPage, error) {
		if req.Limit == 0 {
			req.Limit = 100
		}
		return c.store.AssessmentHistoryPage(ctx, req.ReceiptID, c.destination, req.AfterVersion, req.Limit)
	}),
	bindOperation(OperationSpec{Name: "refusal", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "protected refusal inspection requires a local profile", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req struct {
		RefusalID string `json:"refusal_id"`
	}) (core.Refusal, error) {
		return c.store.Refusal(ctx, req.RefusalID)
	}),
	bindStore(OperationSpec{Name: "use-report", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "protected reports require a local profile", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).UseReport),
	bindStore(OperationSpec{Name: "telemetry-report", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "protected reports require a local profile", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).TelemetryReport),
	bindStore(OperationSpec{Name: "run-report", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "protected reports require a local profile", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).RunReport),
	bindStore(OperationSpec{Name: "conflicts", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "conflict inspection requires a local profile", RemoteAllowed: false, RetryClass: "read"}, (*core.Store).Conflicts),
	bindOperation(OperationSpec{Name: "conflict", SourceFile: "server.go", RequiresLocalDestination: true, LocalDestinationMessage: "conflict inspection requires a local profile", RemoteAllowed: false, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req struct {
		ConflictID string `json:"conflict_id"`
	}) (core.ConflictDetail, error) {
		return c.store.Conflict(ctx, req.ConflictID)
	}),
	bindDestination(OperationSpec{Name: "history", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "read"}, (*core.Store).History),
	bindOperation(OperationSpec{Name: "get", SourceFile: "server.go", RemoteAllowed: true, RetryClass: "read"}, func(ctx context.Context, _ *Server, _ *http.Request, c client, req recordRequest) (core.Record, error) {
		record, err := c.store.Get(ctx, req.RecordID)
		if err == nil && !c.destination.AllowLocal && record.Sensitivity == "local" {
			return core.Record{}, &core.Error{Code: "NOT_FOUND", Message: "record not found"}
		}
		return record, err
	}),
}

func (s *Server) checkExpansionReader(req core.CompileRequest, dest core.Destination) error {
	if req.ExpansionReader == "" {
		return nil
	}
	reader, ok := s.readers[req.ExpansionReader]
	if !ok || reader.repo != req.Scope.Repo || reader.destination != dest {
		return &core.Error{Code: "AUTHORITY_DENIED", Message: "expansion reader must be a configured ordinary profile with the same repository and destination"}
	}
	return nil
}

type recordRequest struct {
	RecordID string `json:"record_id"`
}
type response struct {
	RefusalID string `json:"refusal_id,omitempty"`
	// Admission carries only the refused dimension, policy revision and retry
	// guidance of an admission or closure-capacity refusal; never recipient data.
	Admission *core.EventAdmissionRefusal `json:"admission,omitempty"`
	// Conflict carries the authorized current payload of a VERSION_CONFLICT.
	Conflict *core.VersionConflictDetail `json:"conflict,omitempty"`
	Schema   string                      `json:"schema"`
	OK       bool                        `json:"ok"`
	Status   string                      `json:"status"`
	Data     any                         `json:"data,omitempty"`
	Message  string                      `json:"message,omitempty"`
	// Protocol is the replying party's supported range (server or relay). It
	// is always present from this release; legacy clients ignore it, and its
	// absence identifies a legacy peer.
	Protocol ProtocolRange `json:"protocol"`
}

func writeError(w http.ResponseWriter, status int, code, message string, refusalIDs ...string) {
	id := ""
	if len(refusalIDs) > 0 {
		id = refusalIDs[0]
	}
	writeRefusal(w, status, response{Status: code, Message: message, RefusalID: id})
}

// writeRefusal completes and writes one error envelope; callers supply only
// the code, message and the refusal's own typed fields.
func writeRefusal(w http.ResponseWriter, status int, refused response) {
	refused.Schema, refused.OK, refused.Data, refused.Protocol = "cairn.response/1", false, nil, Protocol
	if refused.Admission != nil && refused.Admission.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(refused.Admission.RetryAfterSeconds))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(refused)
}
func serveJSON[Q any, R any](w http.ResponseWriter, r *http.Request, call func(context.Context, Q) (R, error)) {
	serveServerJSON(nil, client{}, w, r, call)
}

func serveServerJSON[Q any, R any](s *Server, c client, w http.ResponseWriter, r *http.Request, call func(context.Context, Q) (R, error)) {
	opName := strings.TrimPrefix(r.URL.Path, "/v1/")
	noteRefusalCause := func(code string, status int, cause string) {
		if s != nil {
			s.recordRefusal(c.principal, c.machineID, opName, code, status, cause)
		} else {
			logRefusal(os.Stderr, opName, code, status, cause)
		}
	}
	noteRefusal := func(code string, status int) { noteRefusalCause(code, status, "") }
	failDecode := func(msg string) {
		noteRefusal("INVALID_REQUEST", 400)
		writeError(w, 400, "INVALID_REQUEST", msg)
	}
	limit := RequestBodyLimit(opName)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || jsontext.CheckUnicode(body) != nil {
		failDecode("invalid bounded JSON request")
		return
	}
	body, admitted := admitBodyProtocol(w, r, body, noteRefusal)
	if !admitted {
		return
	}
	var req Q
	if err := DecodeRequest(body, &req); err != nil {
		if errors.Is(err, errTrailingRequest) {
			failDecode("expected one JSON request")
			return
		}
		failDecode("invalid bounded JSON request")
		return
	}
	result, err := call(r.Context(), req)
	if err != nil {
		code := core.Code(err)
		cause, ended := failureCause(r.Context(), err)
		if ended {
			code = "TIMEOUT"
		}
		classification := refusal.Classify(code)
		status := classification.HTTPStatus
		message := err.Error()
		if ended {
			message = requestEndedMessage
		} else if classification.HTTPMessage != "" {
			message = classification.HTTPMessage
		}
		refused := response{Status: code, Message: message}
		var failure *core.Error
		if errors.As(err, &failure) {
			refused.RefusalID = failure.RefusalID
			if refusal.CarriesAdmissionDetails(code) && failure.Admission != nil {
				admission := *failure.Admission
				refused.Admission = &admission
			}
			if code == "VERSION_CONFLICT" && failure.Conflict != nil {
				conflict := *failure.Conflict
				refused.Conflict = &conflict
			}
		}
		noteRefusalCause(code, status, cause)
		writeRefusal(w, status, refused)
		return
	}
	// HTTP write errors mean the caller may not have received a committed result;
	// the request's idempotency key remains its recovery mechanism. Never retry here.
	_ = encodeSuccess(w, result)
}

// requestEndedMessage replaces the underlying error text when the request context
// ended, so no driver or store detail reaches the caller.
const requestEndedMessage = "request deadline or caller disconnect ended the operation; its outcome is not confirmed; retry with the same request ID"

// failureCause classifies an untyped operation failure for the refusal log. An
// ended request context (its deadline, or the caller disconnecting) reports
// ended=true whatever error the driver returned after it, because the work was
// abandoned rather than refused by the store. Other untyped failures carrying a
// PostgreSQL error report only its two-character SQLSTATE class. Typed refusals
// and failures without a recognized cause report no cause.
func failureCause(ctx context.Context, err error) (cause string, ended bool) {
	var typed *core.Error
	if !errors.As(err, &typed) {
		ctxErr := ctx.Err()
		if ctxErr == nil {
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				ctxErr = context.DeadlineExceeded
			case errors.Is(err, context.Canceled):
				ctxErr = context.Canceled
			}
		}
		switch {
		case errors.Is(ctxErr, context.DeadlineExceeded):
			return "context_deadline", true
		case errors.Is(ctxErr, context.Canceled):
			return "client_cancel", true
		}
	} else if typed.Code != "STORE_ERROR" {
		return "", false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) == 5 {
		return "sqlstate_" + pgErr.Code[:2], false
	}
	return "", false
}

// logRefusal records one line per refused operation, so failures that callers only
// see individually can be counted from the service journal. It carries the catalog
// operation, the fixed code, the status and, when known, a fixed cause class
// (context_deadline, client_cancel or sqlstate_XX), and never a message or
// request content.
func logRefusal(w io.Writer, operation, code string, status int, cause string) {
	_ = json.NewEncoder(w).Encode(struct {
		Event     string `json:"event"`
		Operation string `json:"operation"`
		Code      string `json:"code"`
		Status    int    `json:"status"`
		Cause     string `json:"cause,omitempty"`
	}{"refusal", operation, code, status, cause})
}

// encodeSuccess writes the one success envelope. Size checks use it too, so a
// bound on the response measures the bytes serveJSON actually sends.
func encodeSuccess(w io.Writer, data any) error {
	return json.NewEncoder(w).Encode(response{Schema: "cairn.response/1", OK: true, Status: "OK", Data: data, Protocol: Protocol})
}

// boundEnvelope refuses a result whose complete success envelope, final newline
// included, exceeds limit bytes. The refusal names no content.
func boundEnvelope(data any, limit int) error {
	var encoded bytes.Buffer
	if err := encodeSuccess(&encoded, data); err != nil {
		return err
	}
	if encoded.Len() > limit {
		return &core.Error{Code: "BUDGET_REFUSED", Message: "response exceeds its byte bound; request fewer items"}
	}
	return nil
}
