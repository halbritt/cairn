package main

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/halbritt/cairn/core"
	"github.com/halbritt/cairn/internal/advice"
)

const workAdviceHelp = `cairn work advice: inspect and maintain historical model advice

Subcommands:
  work advice list --project SLUG --item ITEM [--collection REPO]
  work advice show (--proposal UUID | --request-id UUID) [--collection REPO]
  work advice reject --proposal UUID --version N [--collection REPO]
  work advice undo (--receipt UUID | --request-id UUID) [--collection REPO]
  work advice control (status|get)
  work advice profile (list|show) [FLAGS]
  work advice policy (get|show) [FLAGS]
  work advice reconcile [--collection REPO]
  work advice sweep [--collection REPO]
`

func workAdviceCommand(ctx context.Context, store *core.Store, args []string) (any, error) {
	if len(args) == 0 || hasWorkHelpArg(args) {
		return commandHelp(workAdviceHelp), nil
	}

	sub := args[0]
	switch sub {
	case "list":
		f := flags("work advice list")
		slug := f.String("project", "", "project slug")
		rawItem := f.String("item", "", "item UUID or identifier")
		collection := f.String("collection", "", "collection name")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if *slug == "" {
			return nil, invalid("--project is required")
		}
		if *rawItem == "" {
			return nil, invalid("--item is required")
		}
		if *collection == "" {
			*collection = store.Channel().Repo
			if *collection == "" {
				*collection = "default"
			}
		}

		proj, err := store.GetWorkProject(ctx, *collection, *slug)
		if err != nil {
			return nil, err
		}
		itemUUID, err := store.ResolveWorkItemUUID(ctx, *collection, *slug, *rawItem)
		if err != nil {
			return nil, err
		}

		proposals, err := store.ListAdviceProposals(ctx, proj.BindingID, itemUUID)
		if err != nil {
			return nil, err
		}
		if proposals == nil {
			proposals = make([]*core.WorkAdviceProposal, 0)
		}
		return map[string]any{"proposals": proposals}, nil

	case "show":
		f := flags("work advice show")
		propID := f.String("proposal", "", "proposal UUID")
		reqID := f.String("request-id", "", "request UUID")
		collection := f.String("collection", "", "collection name")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if (*propID == "" && *reqID == "") || (*propID != "" && *reqID != "") {
			return nil, invalid("exactly one of --proposal or --request-id is required")
		}
		if *collection == "" {
			*collection = store.Channel().Repo
			if *collection == "" {
				*collection = "default"
			}
		}

		var job *core.WorkAdviceJob
		var prop *core.WorkAdviceProposal
		var actions []*core.WorkAdviceAction

		if *propID != "" {
			pUUID, err := uuid.Parse(*propID)
			if err != nil || pUUID == uuid.Nil {
				return nil, invalid("proposal must be a valid non-nil UUID")
			}
			prop, actions, err = store.GetAdviceProposal(ctx, pUUID)
			if err != nil {
				return nil, err
			}
			job, err = store.GetAdviceJob(ctx, prop.JobUUID)
			if err != nil {
				return nil, err
			}
		} else {
			rUUID, err := uuid.Parse(*reqID)
			if err != nil || rUUID == uuid.Nil {
				return nil, invalid("request-id must be a valid non-nil UUID")
			}
			job, err = store.GetAdviceJobByRequestUUID(ctx, rUUID)
			if err != nil {
				return nil, err
			}
			prop, actions, err = store.GetAdviceProposalByJobUUID(ctx, job.JobUUID)
			if err != nil {
				return nil, err
			}
		}

		env, err := buildAdviceReviewEnvelope(ctx, store, *collection, job.BindingID, job.PlaneItemUUID, prop, job, actions)
		if err != nil {
			return nil, err
		}
		return env, nil

	case "reject":
		f := flags("work advice reject")
		propID := f.String("proposal", "", "proposal UUID")
		version := f.Int64("version", 0, "proposal review version")
		_ = f.String("collection", "", "collection name")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		if *propID == "" {
			return nil, invalid("--proposal is required")
		}
		if *version <= 0 {
			return nil, invalid("--version is required and must be positive")
		}
		pUUID, err := uuid.Parse(*propID)
		if err != nil || pUUID == uuid.Nil {
			return nil, invalid("proposal must be a valid non-nil UUID")
		}

		if err := store.RejectAdviceProposal(ctx, pUUID, *version); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "undo":
		f := flags("work advice undo")
		receiptID := f.String("receipt", "", "receipt UUID or request UUID")
		requestID := f.String("request-id", "", "request UUID (alias for receipt)")
		_ = f.String("collection", "", "collection name")
		if err := f.Parse(args[1:]); err != nil {
			return nil, invalid(err.Error())
		}
		target := *receiptID
		if target == "" {
			target = *requestID
		}
		if target == "" {
			return nil, invalid("either --receipt or --request-id is required")
		}
		targetUUID, err := uuid.Parse(target)
		if err != nil || targetUUID == uuid.Nil {
			return nil, invalid("receipt / request-id must be a valid non-nil UUID")
		}

		var r *core.WorkAdviceApplicationReceipt
		r, err = store.GetAdviceReceipt(ctx, targetUUID)
		if err != nil {
			r, err = store.GetAdviceReceiptByUUID(ctx, targetUUID)
		}
		if err != nil {
			return nil, err
		}
		if err := store.UndoAdviceApplication(ctx, r.RequestUUID); err != nil {
			return nil, err
		}
		updated, err := store.GetAdviceReceipt(ctx, r.RequestUUID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"receipt": updated}, nil

	case "profile":
		if len(args) < 2 || hasWorkHelpArg(args[1:]) {
			return commandHelp("cairn work advice profile (list|show) [FLAGS]\n"), nil
		}
		switch args[1] {
		case "list":
			profiles, err := store.ListAdviceProfiles(ctx)
			if err != nil {
				return nil, err
			}
			if profiles == nil {
				profiles = make([]*advice.Profile, 0)
			}
			return map[string]any{"profiles": profiles}, nil

		case "show":
			f := flags("work advice profile show")
			name := f.String("profile", "", "profile name")
			if err := f.Parse(args[2:]); err != nil {
				return nil, invalid(err.Error())
			}
			if *name == "" {
				return nil, invalid("--profile is required")
			}
			prof, err := store.GetAdviceProfile(ctx, *name)
			if err != nil {
				return nil, err
			}
			return map[string]any{"profile": prof}, nil

		default:
			return nil, invalid(fmt.Sprintf("unknown work advice profile subcommand %q", args[1]))
		}

	case "policy":
		if len(args) < 2 || hasWorkHelpArg(args[1:]) {
			return commandHelp("cairn work advice policy (get|show) [FLAGS]\n"), nil
		}
		switch args[1] {
		case "get", "show":
			f := flags("work advice policy " + args[1])
			slug := f.String("project", "", "project slug")
			collection := f.String("collection", "", "collection name")
			if err := f.Parse(args[2:]); err != nil {
				return nil, invalid(err.Error())
			}
			if *slug == "" {
				return nil, invalid("--project is required")
			}
			if *collection == "" {
				*collection = store.Channel().Repo
				if *collection == "" {
					*collection = "default"
				}
			}

			proj, err := store.GetWorkProject(ctx, *collection, *slug)
			if err != nil {
				return nil, err
			}
			pol, err := store.GetWorkAdvicePolicyDetail(ctx, proj.BindingID)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"binding_id":      proj.BindingID,
				"policy_revision": pol.PolicyRevision,
				"allowed_fields":  pol.AllowedFields,
			}, nil

		default:
			return nil, invalid(fmt.Sprintf("unknown work advice policy subcommand %q", args[1]))
		}

	case "control":
		if len(args) < 2 || hasWorkHelpArg(args[1:]) {
			return commandHelp("cairn work advice control (status|get)\n"), nil
		}
		switch args[1] {
		case "status", "get":
			ctrl, err := store.GetAdviceControl(ctx)
			if err != nil {
				return nil, err
			}
			st, err := store.GetWorkFeatureStatus(ctx, "work-advice/1")
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"feature_status":     st,
				"generation_enabled": ctrl.GenerationEnabled,
				"apply_enabled":      ctrl.ApplyEnabled,
				"updated_at":         ctrl.UpdatedAt.UTC().Format(time.RFC3339),
			}, nil
		default:
			return nil, invalid(fmt.Sprintf("unknown work advice control subcommand %q", args[1]))
		}

	case "reconcile":
		reconciled, err := store.ReconcileAdviceJobs(ctx)
		if err != nil {
			return nil, err
		}
		if reconciled == nil {
			reconciled = make([]core.ReconciledAdviceJob, 0)
		}
		swept, err := store.SweepExpiredAdvice(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"reconciled": reconciled,
			"swept":      swept,
		}, nil

	case "sweep":
		swept, err := store.SweepExpiredAdvice(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"swept": swept}, nil

	default:
		return nil, invalid(fmt.Sprintf("unknown work advice subcommand %q", sub))
	}
}
