package mcp

import (
	"context"
	"slices"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
)

type listPromotionsInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
	Stage   string `json:"stage,omitempty" jsonschema:"Only return Promotions to this Stage."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum number of Promotions to return. Defaults to 20."`
}

type promotionSummary struct {
	Name       string `json:"name"`
	Stage      string `json:"stage"`
	Freight    string `json:"freight,omitempty"`
	Phase      string `json:"phase,omitempty"`
	Message    string `json:"message,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

type listPromotionsOutput struct {
	Promotions []promotionSummary `json:"promotions"`
	// Total is how many Promotions matched, of which at most limit were
	// returned.
	Total int `json:"total"`
}

func (t *tools) listPromotions(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in listPromotionsInput,
) (*sdk.CallToolResult, listPromotionsOutput, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, listPromotionsOutput{}, err
	}
	list := &kargoapi.PromotionList{}
	if err := t.client.List(
		ctx,
		list,
		client.InNamespace(in.Project),
	); err != nil {
		return nil, listPromotionsOutput{}, clientError(ctx, err)
	}
	matched := make([]*kargoapi.Promotion, 0, len(list.Items))
	for i := range list.Items {
		promotion := &list.Items[i]
		if in.Stage != "" && promotion.Spec.Stage != in.Stage {
			continue
		}
		matched = append(matched, promotion)
	}
	slices.SortFunc(matched, func(lhs, rhs *kargoapi.Promotion) int {
		return newestFirst(lhs, rhs)
	})
	out := listPromotionsOutput{
		Promotions: make(
			[]promotionSummary,
			0,
			min(len(matched), defaultListLimit),
		),
		Total: len(matched),
	}
	for _, promotion := range limit(matched, in.Limit) {
		out.Promotions = append(out.Promotions, promotionSummary{
			Name:       promotion.Name,
			Stage:      promotion.Spec.Stage,
			Freight:    promotion.Spec.Freight,
			Phase:      string(promotion.Status.Phase),
			Message:    promotion.Status.Message,
			CreatedAt:  formatTime(&promotion.CreationTimestamp),
			FinishedAt: formatTime(promotion.Status.FinishedAt),
		})
	}
	return nil, out, nil
}

type getPromotionInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
	Name    string `json:"name" jsonschema:"Name of the Promotion."`
}

func (t *tools) getPromotion(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in getPromotionInput,
) (*sdk.CallToolResult, any, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, nil, err
	}
	if err := requireArg("name", in.Name); err != nil {
		return nil, nil, err
	}
	promotion := &kargoapi.Promotion{}
	if err := t.client.Get(
		ctx,
		client.ObjectKey{Namespace: in.Project, Name: in.Name},
		promotion,
	); err != nil {
		return nil, nil, clientError(ctx, err)
	}
	return objectResult(ctx, promotion)
}
