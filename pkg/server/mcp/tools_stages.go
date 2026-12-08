package mcp

import (
	"context"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	"github.com/akuity/kargo/pkg/api"
)

type listStagesInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
	// nolint: lll
	Warehouse string `json:"warehouse,omitempty" jsonschema:"Only return Stages that request Freight originating from this Warehouse."`
}

type stageSummary struct {
	Name   string            `json:"name"`
	Ready  *conditionSummary `json:"ready,omitempty"`
	Health string            `json:"health,omitempty"`
	// FreightOrigins describe where the Stage requests Freight from, which
	// is what links Stages into a pipeline.
	FreightOrigins       []freightOrigin `json:"freightOrigins,omitempty"`
	CurrentFreight       []freightRef    `json:"currentFreight,omitempty"`
	CurrentPromotion     *promotionRef   `json:"currentPromotion,omitempty"`
	LastPromotion        *promotionRef   `json:"lastPromotion,omitempty"`
	AutoPromotionEnabled bool            `json:"autoPromotionEnabled,omitempty"`
}

// freightOrigin describes Freight a Stage requests: where it originates, and
// whether the Stage takes it directly from there or once it has been through
// the upstream Stages named.
type freightOrigin struct {
	Origin         string   `json:"origin"`
	Direct         bool     `json:"direct,omitempty"`
	UpstreamStages []string `json:"upstreamStages,omitempty"`
}

type freightRef struct {
	Name   string `json:"name"`
	Origin string `json:"origin,omitempty"`
}

type promotionRef struct {
	Name       string `json:"name"`
	Freight    string `json:"freight,omitempty"`
	Phase      string `json:"phase,omitempty"`
	Message    string `json:"message,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

type listStagesOutput struct {
	Stages []stageSummary `json:"stages"`
}

func (t *tools) listStages(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in listStagesInput,
) (*sdk.CallToolResult, listStagesOutput, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, listStagesOutput{}, err
	}
	list := &kargoapi.StageList{}
	if err := t.client.List(
		ctx,
		list,
		client.InNamespace(in.Project),
	); err != nil {
		return nil, listStagesOutput{}, clientError(ctx, err)
	}
	out := listStagesOutput{Stages: make([]stageSummary, 0, len(list.Items))}
	for _, stage := range list.Items {
		if in.Warehouse != "" &&
			!api.StageMatchesAnyWarehouse(&stage, []string{in.Warehouse}) {
			continue
		}
		out.Stages = append(out.Stages, summarizeStage(&stage))
	}
	slices.SortFunc(out.Stages, func(lhs, rhs stageSummary) int {
		return strings.Compare(lhs.Name, rhs.Name)
	})
	return nil, out, nil
}

func summarizeStage(stage *kargoapi.Stage) stageSummary {
	summary := stageSummary{
		Name:                 stage.Name,
		Ready:                readyCondition(stage.Status.Conditions),
		CurrentPromotion:     summarizePromotionRef(stage.Status.CurrentPromotion),
		LastPromotion:        summarizePromotionRef(stage.Status.LastPromotion),
		AutoPromotionEnabled: stage.Status.AutoPromotionEnabled,
	}
	if stage.Status.Health != nil {
		summary.Health = string(stage.Status.Health.Status)
	}
	for _, req := range stage.Spec.RequestedFreight {
		summary.FreightOrigins = append(summary.FreightOrigins, freightOrigin{
			Origin:         formatOrigin(req.Origin),
			Direct:         req.Sources.Direct,
			UpstreamStages: req.Sources.Stages,
		})
	}
	if current := stage.Status.FreightHistory.Current(); current != nil {
		for _, key := range sortedKeys(current.Freight) {
			ref := current.Freight[key]
			summary.CurrentFreight = append(summary.CurrentFreight, freightRef{
				Name:   ref.Name,
				Origin: formatOrigin(ref.Origin),
			})
		}
	}
	return summary
}

func summarizePromotionRef(ref *kargoapi.PromotionReference) *promotionRef {
	if ref == nil {
		return nil
	}
	summary := &promotionRef{
		Name:       ref.Name,
		FinishedAt: formatTime(ref.FinishedAt),
	}
	if ref.Freight != nil {
		summary.Freight = ref.Freight.Name
	}
	if ref.Status != nil {
		summary.Phase = string(ref.Status.Phase)
		summary.Message = ref.Status.Message
	}
	return summary
}

type getStageInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
	Name    string `json:"name" jsonschema:"Name of the Stage."`
}

func (t *tools) getStage(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in getStageInput,
) (*sdk.CallToolResult, any, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, nil, err
	}
	if err := requireArg("name", in.Name); err != nil {
		return nil, nil, err
	}
	stage := &kargoapi.Stage{}
	if err := t.client.Get(
		ctx,
		client.ObjectKey{Namespace: in.Project, Name: in.Name},
		stage,
	); err != nil {
		return nil, nil, clientError(ctx, err)
	}
	return objectResult(ctx, stage)
}
