package mcp

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	libhttp "github.com/akuity/kargo/pkg/http"
)

type listFreightInput struct {
	Project   string `json:"project" jsonschema:"Name of the Project."`
	Warehouse string `json:"warehouse,omitempty" jsonschema:"Only return Freight originating from this Warehouse."`
	Stage     string `json:"stage,omitempty" jsonschema:"Only return Freight currently in use by this Stage."`
	Limit     int    `json:"limit,omitempty" jsonschema:"Maximum number of pieces of Freight to return. Defaults to 20."`
}

type freightSummary struct {
	Name      string `json:"name"`
	Alias     string `json:"alias,omitempty"`
	Origin    string `json:"origin,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
	// Images are formatted repoURL:tag@digest.
	Images []string `json:"images,omitempty"`
	// Commits are formatted repoURL@id, followed by the tag or branch.
	Commits []string `json:"commits,omitempty"`
	// Charts are formatted repoURL[/name]:version.
	Charts []string `json:"charts,omitempty"`
	// Artifacts are other artifacts, formatted type subscription version.
	Artifacts []string `json:"artifacts,omitempty"`
	// CurrentlyIn, VerifiedIn and ApprovedFor name Stages.
	CurrentlyIn []string `json:"currentlyIn,omitempty"`
	VerifiedIn  []string `json:"verifiedIn,omitempty"`
	ApprovedFor []string `json:"approvedFor,omitempty"`
}

type listFreightOutput struct {
	Freight []freightSummary `json:"freight"`
	// Total is how many pieces of Freight matched, of which at most limit
	// were returned.
	Total int `json:"total"`
}

func (t *tools) listFreight(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in listFreightInput,
) (*sdk.CallToolResult, listFreightOutput, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, listFreightOutput{}, err
	}
	list := &kargoapi.FreightList{}
	if err := t.client.List(
		ctx,
		list,
		client.InNamespace(in.Project),
	); err != nil {
		return nil, listFreightOutput{}, clientError(ctx, err)
	}
	matched := make([]*kargoapi.Freight, 0, len(list.Items))
	for i := range list.Items {
		freight := &list.Items[i]
		if in.Warehouse != "" &&
			(freight.Origin.Kind != kargoapi.FreightOriginKindWarehouse ||
				freight.Origin.Name != in.Warehouse) {
			continue
		}
		if _, ok := freight.Status.CurrentlyIn[in.Stage]; in.Stage != "" && !ok {
			continue
		}
		matched = append(matched, freight)
	}
	slices.SortFunc(matched, func(lhs, rhs *kargoapi.Freight) int {
		return newestFirst(lhs, rhs)
	})
	out := listFreightOutput{
		Freight: make([]freightSummary, 0, min(len(matched), defaultListLimit)),
		Total:   len(matched),
	}
	for _, freight := range limit(matched, in.Limit) {
		out.Freight = append(out.Freight, summarizeFreight(freight))
	}
	return nil, out, nil
}

func summarizeFreight(freight *kargoapi.Freight) freightSummary {
	summary := freightSummary{
		Name:        freight.Name,
		Alias:       freight.Alias,
		Origin:      formatOrigin(freight.Origin),
		CreatedAt:   formatTime(&freight.CreationTimestamp),
		CurrentlyIn: sortedKeys(freight.Status.CurrentlyIn),
		VerifiedIn:  sortedKeys(freight.Status.VerifiedIn),
		ApprovedFor: sortedKeys(freight.Status.ApprovedFor),
	}
	for _, image := range freight.Images {
		s := image.RepoURL
		if image.Tag != "" {
			s += ":" + image.Tag
		}
		if image.Digest != "" {
			s += "@" + image.Digest
		}
		summary.Images = append(summary.Images, s)
	}
	for _, commit := range freight.Commits {
		s := commit.RepoURL + "@" + commit.ID
		switch {
		case commit.Tag != "":
			s += " (tag " + commit.Tag + ")"
		case commit.Branch != "":
			s += " (branch " + commit.Branch + ")"
		}
		summary.Commits = append(summary.Commits, s)
	}
	for _, chart := range freight.Charts {
		s := chart.RepoURL
		if chart.Name != "" {
			s += "/" + chart.Name
		}
		summary.Charts = append(summary.Charts, s+":"+chart.Version)
	}
	for _, artifact := range freight.Artifacts {
		summary.Artifacts = append(
			summary.Artifacts,
			artifact.ArtifactType+" "+artifact.SubscriptionName+" "+artifact.Version,
		)
	}
	return summary
}

type getFreightInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
	Name    string `json:"name" jsonschema:"Name or alias of the piece of Freight."`
}

func (t *tools) getFreight(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in getFreightInput,
) (*sdk.CallToolResult, any, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, nil, err
	}
	if err := requireArg("name", in.Name); err != nil {
		return nil, nil, err
	}
	freight := &kargoapi.Freight{}
	err := t.client.Get(
		ctx,
		client.ObjectKey{Namespace: in.Project, Name: in.Name},
		freight,
	)
	if err == nil {
		return objectResult(ctx, freight)
	}
	if !apierrors.IsNotFound(err) {
		return nil, nil, clientError(ctx, err)
	}
	// There is no Freight by that name. Perhaps it is an alias.
	list := &kargoapi.FreightList{}
	if err = t.client.List(
		ctx,
		list,
		client.InNamespace(in.Project),
		client.MatchingLabels{kargoapi.LabelKeyAlias: in.Name},
	); err != nil {
		return nil, nil, clientError(ctx, err)
	}
	// Answered as the REST API answers the same lookup.
	switch len(list.Items) {
	case 0:
		return nil, nil, libhttp.ErrorStr(
			fmt.Sprintf(
				"Freight with name or alias %q not found in project %q",
				in.Name, in.Project,
			),
			http.StatusNotFound,
		)
	case 1:
		return objectResult(ctx, &list.Items[0])
	default:
		names := make([]string, len(list.Items))
		for i, item := range list.Items {
			names[i] = item.Name
		}
		return nil, nil, libhttp.ErrorStr(
			fmt.Sprintf(
				"alias %q is shared by multiple pieces of Freight in project %q "+
					"(%s); refer to the Freight by name",
				in.Name, in.Project, strings.Join(names, ", "),
			),
			http.StatusConflict,
		)
	}
}
