package mcp

import (
	"context"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
)

type listWarehousesInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
}

type warehouseSummary struct {
	Name  string            `json:"name"`
	Ready *conditionSummary `json:"ready,omitempty"`
	// Subscriptions name the kind and repository of each subscription, e.g.
	// "image ghcr.io/example/app".
	Subscriptions []string `json:"subscriptions,omitempty"`
	// LastFreight is the name of the Freight the Warehouse produced last.
	LastFreight string `json:"lastFreight,omitempty"`
}

type listWarehousesOutput struct {
	Warehouses []warehouseSummary `json:"warehouses"`
}

func (t *tools) listWarehouses(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in listWarehousesInput,
) (*sdk.CallToolResult, listWarehousesOutput, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, listWarehousesOutput{}, err
	}
	list := &kargoapi.WarehouseList{}
	if err := t.client.List(
		ctx,
		list,
		client.InNamespace(in.Project),
	); err != nil {
		return nil, listWarehousesOutput{}, clientError(ctx, err)
	}
	out := listWarehousesOutput{
		Warehouses: make([]warehouseSummary, 0, len(list.Items)),
	}
	for _, warehouse := range list.Items {
		out.Warehouses = append(out.Warehouses, warehouseSummary{
			Name:  warehouse.Name,
			Ready: readyCondition(warehouse.Status.Conditions),
			// A Warehouse read from the API server has its subscriptions only in
			// typed form; see WarehouseSpec.UnmarshalJSON.
			Subscriptions: summarizeSubscriptions(
				warehouse.Spec.InternalSubscriptions,
			),
			LastFreight: warehouse.Status.LastFreightID,
		})
	}
	slices.SortFunc(out.Warehouses, func(lhs, rhs warehouseSummary) int {
		return strings.Compare(lhs.Name, rhs.Name)
	})
	return nil, out, nil
}

// summarizeSubscriptions names the kind and repository of each of a
// Warehouse's subscriptions, or, for a generic subscription, its type and
// name. get_warehouse returns them in full.
func summarizeSubscriptions(subs []kargoapi.RepoSubscription) []string {
	summaries := make([]string, 0, len(subs))
	for _, sub := range subs {
		switch {
		case sub.Git != nil:
			summaries = append(summaries, "git "+sub.Git.RepoURL)
		case sub.Image != nil:
			summaries = append(summaries, "image "+sub.Image.RepoURL)
		case sub.Chart != nil:
			summary := "chart " + sub.Chart.RepoURL
			if sub.Chart.Name != "" {
				summary += " " + sub.Chart.Name
			}
			summaries = append(summaries, summary)
		case sub.Subscription != nil:
			summaries = append(
				summaries,
				sub.Subscription.SubscriptionType+" "+sub.Name,
			)
		}
	}
	return summaries
}

type getWarehouseInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
	Name    string `json:"name" jsonschema:"Name of the Warehouse."`
}

func (t *tools) getWarehouse(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in getWarehouseInput,
) (*sdk.CallToolResult, any, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, nil, err
	}
	if err := requireArg("name", in.Name); err != nil {
		return nil, nil, err
	}
	warehouse := &kargoapi.Warehouse{}
	if err := t.client.Get(
		ctx,
		client.ObjectKey{Namespace: in.Project, Name: in.Name},
		warehouse,
	); err != nil {
		return nil, nil, clientError(ctx, err)
	}
	return objectResult(ctx, warehouse)
}
