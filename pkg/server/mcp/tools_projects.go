package mcp

import (
	"context"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	"github.com/akuity/kargo/pkg/server/user"
)

type listProjectsInput struct {
	// nolint: lll
	Mine   bool   `json:"mine,omitempty" jsonschema:"Only return Projects the user is a member of: those in which their SSO identity maps to a ServiceAccount."`
	Filter string `json:"filter,omitempty" jsonschema:"Case-insensitive substring of the names of Projects to return."`
}

type projectSummary struct {
	Name  string                 `json:"name"`
	Ready *conditionSummary      `json:"ready,omitempty"`
	Stats *kargoapi.ProjectStats `json:"stats,omitempty"`
}

type listProjectsOutput struct {
	Projects []projectSummary `json:"projects"`
}

func (t *tools) listProjects(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in listProjectsInput,
) (*sdk.CallToolResult, listProjectsOutput, error) {
	list := &kargoapi.ProjectList{}
	if err := t.client.List(ctx, list); err != nil {
		return nil, listProjectsOutput{}, clientError(ctx, err)
	}
	id, hasID := user.IdentityFromContext(ctx)
	filter := strings.ToLower(in.Filter)
	out := listProjectsOutput{
		Projects: make([]projectSummary, 0, len(list.Items)),
	}
	for _, project := range list.Items {
		if in.Mine && (!hasID || !id.MemberOf(project.Name)) {
			continue
		}
		if !strings.Contains(strings.ToLower(project.Name), filter) {
			continue
		}
		out.Projects = append(out.Projects, projectSummary{
			Name:  project.Name,
			Ready: readyCondition(project.Status.Conditions),
			Stats: project.Status.Stats,
		})
	}
	slices.SortFunc(out.Projects, func(lhs, rhs projectSummary) int {
		return strings.Compare(lhs.Name, rhs.Name)
	})
	return nil, out, nil
}

type getProjectInput struct {
	Project string `json:"project" jsonschema:"Name of the Project."`
}

func (t *tools) getProject(
	ctx context.Context,
	_ *sdk.CallToolRequest,
	in getProjectInput,
) (*sdk.CallToolResult, any, error) {
	if err := requireArg("project", in.Project); err != nil {
		return nil, nil, err
	}
	project := &kargoapi.Project{}
	if err := t.client.Get(
		ctx,
		client.ObjectKey{Name: in.Project},
		project,
	); err != nil {
		return nil, nil, clientError(ctx, err)
	}
	return objectResult(ctx, project)
}
