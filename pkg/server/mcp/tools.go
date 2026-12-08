package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	libhttp "github.com/akuity/kargo/pkg/http"
)

// defaultListLimit is how many items the list tools for potentially long
// lists (Freight, Promotions) return when the caller does not say.
const defaultListLimit = 20

// tools implements every MCP tool. It holds only a client.Reader, so no tool
// can write.
type tools struct {
	client client.Reader
}

// registerTools registers every tool with the server. Every tool is read-only
// and is declared as such to clients.
func registerTools(server *sdk.Server, c client.Reader) {
	t := &tools{client: c}

	sdk.AddTool(server, readOnlyTool(
		"list_projects",
		"List Projects",
		"List the Kargo Projects the user can see, with their readiness "+
			"and counts of their Warehouses and Stages.",
	), t.listProjects)
	sdk.AddTool(server, readOnlyTool(
		"get_project",
		"Get Project",
		"Get a Project resource in full.",
	), t.getProject)

	sdk.AddTool(server, readOnlyTool(
		"list_warehouses",
		"List Warehouses",
		"List a Project's Warehouses, with the repositories each subscribes "+
			"to and the Freight it produced last.",
	), t.listWarehouses)
	sdk.AddTool(server, readOnlyTool(
		"get_warehouse",
		"Get Warehouse",
		"Get a Warehouse resource in full, including its subscriptions and "+
			"the artifacts it has discovered.",
	), t.getWarehouse)

	sdk.AddTool(server, readOnlyTool(
		"list_stages",
		"List Stages",
		"List a Project's Stages: the pipeline Freight is promoted through. "+
			"Each Stage's freightOrigins say which Warehouses it requests "+
			"Freight from and whether directly or from which upstream Stages. "+
			"Also gives each Stage's health, the Freight it currently uses and "+
			"its latest Promotion.",
	), t.listStages)
	sdk.AddTool(server, readOnlyTool(
		"get_stage",
		"Get Stage",
		"Get a Stage resource in full, including its promotion template, "+
			"verification settings and Freight history.",
	), t.getStage)

	sdk.AddTool(server, readOnlyTool(
		"list_freight",
		"List Freight",
		"List a Project's Freight, newest first, with the artifacts in each "+
			"piece and the Stages it is in use by, verified in and approved "+
			"for. Optionally filtered by Warehouse or by the Stage using it.",
	), t.listFreight)
	sdk.AddTool(server, readOnlyTool(
		"get_freight",
		"Get Freight",
		"Get a Freight resource in full, by name or by alias.",
	), t.getFreight)

	sdk.AddTool(server, readOnlyTool(
		"list_promotions",
		"List Promotions",
		"List a Project's Promotions, newest first, with the Stage and "+
			"Freight of each and how it went. Optionally filtered by Stage.",
	), t.listPromotions)
	sdk.AddTool(server, readOnlyTool(
		"get_promotion",
		"Get Promotion",
		"Get a Promotion resource in full, including its steps and the "+
			"outcome of each.",
	), t.getPromotion)
}

// readOnlyTool describes a tool that reads Kargo resources and changes
// nothing.
func readOnlyTool(name, title, description string) *sdk.Tool {
	openWorld := false
	return &sdk.Tool{
		Name:        name,
		Title:       title,
		Description: description,
		Annotations: &sdk.ToolAnnotations{
			Title:         title,
			ReadOnlyHint:  true,
			OpenWorldHint: &openWorld,
		},
	}
}

// requireArg returns a client-facing error if the named argument is empty.
func requireArg(name, value string) error {
	if value == "" {
		return libhttp.ErrorStr(
			fmt.Sprintf("argument %q is required", name),
			http.StatusBadRequest,
		)
	}
	return nil
}

// objectResult returns a tool result carrying obj as JSON, after trimming
// metadata of no use to a reader. A full resource has no output schema, so it
// is sent once, as text, rather than a second time as structured content.
func objectResult(
	ctx context.Context,
	obj client.Object,
) (*sdk.CallToolResult, any, error) {
	trimMetadata(obj)
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, nil, clientError(ctx, err)
	}
	return &sdk.CallToolResult{
		Content: []sdk.Content{&sdk.TextContent{Text: string(data)}},
	}, nil, nil
}

// trimMetadata removes metadata of no use to a reader of the object, which
// would otherwise take up a good part of a model's context: the managed
// fields and the last applied configuration kubectl records.
func trimMetadata(obj metav1.Object) {
	obj.SetManagedFields(nil)
	if annotations := obj.GetAnnotations(); annotations != nil {
		delete(annotations, corev1.LastAppliedConfigAnnotation)
		obj.SetAnnotations(annotations)
	}
}

// formatTime formats t in RFC 3339 form, or returns an empty string if t is
// unset.
func formatTime(t *metav1.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// conditionSummary is the gist of a status condition.
type conditionSummary struct {
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// readyCondition summarizes the Ready condition among conditions, or returns
// nil if there is none.
func readyCondition(conditions []metav1.Condition) *conditionSummary {
	c := meta.FindStatusCondition(conditions, kargoapi.ConditionTypeReady)
	if c == nil {
		return nil
	}
	return &conditionSummary{
		Status:  string(c.Status),
		Reason:  c.Reason,
		Message: c.Message,
	}
}

// formatOrigin formats a Freight origin as Kind/name, e.g. Warehouse/my-wh.
func formatOrigin(origin kargoapi.FreightOrigin) string {
	if origin.Name == "" {
		return ""
	}
	return string(origin.Kind) + "/" + origin.Name
}

// sortedKeys returns the keys of m in ascending order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// newestFirst orders objects by creation time, newest first, and by name,
// descending, among those created at the same time.
func newestFirst(lhs, rhs metav1.Object) int {
	if c := rhs.GetCreationTimestamp().Compare(
		lhs.GetCreationTimestamp().Time,
	); c != 0 {
		return c
	}
	return strings.Compare(rhs.GetName(), lhs.GetName())
}

// limit returns the first n items, or the first defaultListLimit items when n
// is not positive.
func limit[T any](items []T, n int) []T {
	n = cmp.Or(max(n, 0), defaultListLimit)
	if len(items) <= n {
		return items
	}
	return items[:n]
}
