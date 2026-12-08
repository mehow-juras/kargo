package mcp

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	libhttp "github.com/akuity/kargo/pkg/http"
	"github.com/akuity/kargo/pkg/server/user"
)

const testProject = "test-project"

var testTime = time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)

// createdAt returns ObjectMeta for an object in the test Project created the
// given number of minutes after testTime.
func createdAt(name string, minutes int) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Namespace: testProject,
		Name:      name,
		CreationTimestamp: metav1.NewTime(
			testTime.Add(time.Duration(minutes) * time.Minute),
		),
	}
}

// newTestObjects returns a small but complete Project: a Warehouse feeding a
// test Stage, which feeds a prod Stage, plus Freight and Promotions.
func newTestObjects(t *testing.T) []client.Object {
	t.Helper()
	whOrigin := kargoapi.FreightOrigin{
		Kind: kargoapi.FreightOriginKindWarehouse,
		Name: "wh",
	}
	lastApplied := map[string]string{
		corev1.LastAppliedConfigAnnotation: "{}",
		"keep":                             "me",
	}
	return []client.Object{
		&kargoapi.Project{
			ObjectMeta: metav1.ObjectMeta{Name: testProject},
			Status: kargoapi.ProjectStatus{
				Conditions: []metav1.Condition{{
					Type:   kargoapi.ConditionTypeReady,
					Status: metav1.ConditionTrue,
					Reason: "Ready",
				}},
				Stats: &kargoapi.ProjectStats{
					Stages: kargoapi.StageStats{Count: 2},
				},
			},
		},
		&kargoapi.Project{ObjectMeta: metav1.ObjectMeta{Name: "other-project"}},
		&kargoapi.Warehouse{
			ObjectMeta: createdAt("wh", 0),
			Spec: kargoapi.WarehouseSpec{
				// The typed form is the one that survives a round trip through
				// the API server; see WarehouseSpec.MarshalJSON.
				InternalSubscriptions: []kargoapi.RepoSubscription{
					{Image: &kargoapi.ImageSubscription{RepoURL: "ghcr.io/example/app"}},
					{Git: &kargoapi.GitSubscription{RepoURL: "https://github.com/example/repo"}},
					{
						Chart: &kargoapi.ChartSubscription{
							RepoURL: "https://charts.example.com",
							Name:    "app",
						},
					},
					{
						Name:         "thing",
						Subscription: &kargoapi.Subscription{SubscriptionType: "custom"},
					},
				},
			},
			Status: kargoapi.WarehouseStatus{LastFreightID: "f2"},
		},
		&kargoapi.Stage{
			ObjectMeta: createdAt("test", 0),
			Spec: kargoapi.StageSpec{
				RequestedFreight: []kargoapi.FreightRequest{{
					Origin:  whOrigin,
					Sources: kargoapi.FreightSources{Direct: true},
				}},
			},
			Status: kargoapi.StageStatus{
				Health: &kargoapi.Health{Status: kargoapi.HealthStateHealthy},
				FreightHistory: kargoapi.FreightHistory{{
					Freight: map[string]kargoapi.FreightReference{
						"Warehouse/wh": {Name: "f1", Origin: whOrigin},
					},
				}},
				LastPromotion: &kargoapi.PromotionReference{
					Name:    "p1",
					Freight: &kargoapi.FreightReference{Name: "f1"},
					Status: &kargoapi.PromotionStatus{
						Phase: kargoapi.PromotionPhaseSucceeded,
					},
					FinishedAt: &metav1.Time{Time: testTime},
				},
			},
		},
		&kargoapi.Stage{
			ObjectMeta: createdAt("prod", 0),
			Spec: kargoapi.StageSpec{
				RequestedFreight: []kargoapi.FreightRequest{{
					Origin:  whOrigin,
					Sources: kargoapi.FreightSources{Stages: []string{"test"}},
				}},
			},
		},
		&kargoapi.Stage{
			ObjectMeta: createdAt("other", 0),
			Spec: kargoapi.StageSpec{
				RequestedFreight: []kargoapi.FreightRequest{{
					Origin: kargoapi.FreightOrigin{
						Kind: kargoapi.FreightOriginKindWarehouse,
						Name: "other-wh",
					},
					Sources: kargoapi.FreightSources{Direct: true},
				}},
			},
		},
		&kargoapi.Freight{
			ObjectMeta: func() metav1.ObjectMeta {
				m := createdAt("f1", 1)
				m.Labels = map[string]string{kargoapi.LabelKeyAlias: "frozen-fox"}
				m.Annotations = lastApplied
				m.ManagedFields = []metav1.ManagedFieldsEntry{{
					Manager:    "kubectl",
					Operation:  metav1.ManagedFieldsOperationUpdate,
					APIVersion: kargoapi.GroupVersion.String(),
					FieldsType: "FieldsV1",
				}}
				return m
			}(),
			Alias:  "frozen-fox",
			Origin: whOrigin,
			Images: []kargoapi.Image{{
				RepoURL: "ghcr.io/example/app",
				Tag:     "v1.0.0",
				Digest:  "sha256:abc",
			}},
			Commits: []kargoapi.GitCommit{{
				RepoURL: "https://github.com/example/repo",
				ID:      "deadbeef",
				Tag:     "v1.0.0",
			}},
			Charts: []kargoapi.Chart{{
				RepoURL: "https://charts.example.com",
				Name:    "app",
				Version: "1.0.0",
			}},
			Artifacts: []kargoapi.ArtifactReference{{
				ArtifactType:     "custom",
				SubscriptionName: "thing",
				Version:          "42",
			}},
			Status: kargoapi.FreightStatus{
				CurrentlyIn: map[string]kargoapi.CurrentStage{"test": {}},
				VerifiedIn:  map[string]kargoapi.VerifiedStage{"test": {}},
				ApprovedFor: map[string]kargoapi.ApprovedStage{"prod": {}},
			},
		},
		&kargoapi.Freight{ObjectMeta: createdAt("f2", 2), Origin: whOrigin},
		&kargoapi.Freight{
			ObjectMeta: createdAt("f3", 3),
			Origin: kargoapi.FreightOrigin{
				Kind: kargoapi.FreightOriginKindWarehouse,
				Name: "other-wh",
			},
		},
		&kargoapi.Promotion{
			ObjectMeta: createdAt("p1", 1),
			Spec:       kargoapi.PromotionSpec{Stage: "test", Freight: "f1"},
			Status: kargoapi.PromotionStatus{
				Phase:      kargoapi.PromotionPhaseSucceeded,
				FinishedAt: &metav1.Time{Time: testTime.Add(2 * time.Minute)},
			},
		},
		&kargoapi.Promotion{
			ObjectMeta: createdAt("p2", 2),
			Spec:       kargoapi.PromotionSpec{Stage: "prod", Freight: "f1"},
			Status:     kargoapi.PromotionStatus{Phase: kargoapi.PromotionPhaseRunning},
		},
		&kargoapi.Promotion{
			ObjectMeta: createdAt("p3", 3),
			Spec:       kargoapi.PromotionSpec{Stage: "test", Freight: "f2"},
			Status: kargoapi.PromotionStatus{
				Phase:   kargoapi.PromotionPhaseFailed,
				Message: "step 2 failed",
			},
		},
	}
}

func newTestTools(t *testing.T) *tools {
	t.Helper()
	return &tools{client: newTestClient(t, newTestObjects(t)...)}
}

func requireStatus(t *testing.T, err error, code int) {
	t.Helper()
	var httpErr *libhttp.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, code, httpErr.Code())
}

func requireBadRequest(t *testing.T, err error) {
	t.Helper()
	requireStatus(t, err, http.StatusBadRequest)
}

// objectFrom requires that res carries a single resource, as JSON text, and
// returns it decoded.
func objectFrom[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	var obj T
	require.NoError(t, json.Unmarshal(textContent(t, res), &obj))
	return obj
}

func Test_tools_listProjects(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name     string
		identity user.Identity
		in       listProjectsInput
		assert   func(*testing.T, listProjectsOutput, error)
	}{
		{
			name: "all Projects",
			in:   listProjectsInput{},
			assert: func(t *testing.T, out listProjectsOutput, err error) {
				require.NoError(t, err)
				require.Len(t, out.Projects, 2)
				require.Equal(t, "other-project", out.Projects[0].Name)
				require.Equal(t, testProject, out.Projects[1].Name)
				require.Equal(
					t,
					&conditionSummary{Status: "True", Reason: "Ready"},
					out.Projects[1].Ready,
				)
				require.Equal(t, int64(2), out.Projects[1].Stats.Stages.Count)
			},
		},
		{
			name: "filtered by name",
			in:   listProjectsInput{Filter: "OTHER"},
			assert: func(t *testing.T, out listProjectsOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, []projectSummary{{Name: "other-project"}}, out.Projects)
			},
		},
		{
			name: "only the user's",
			identity: user.OIDCUser{
				ServiceAccountsByNamespace: map[string]map[types.NamespacedName]struct{}{
					testProject: {{Namespace: testProject, Name: "sa"}: {}},
				},
			},
			in: listProjectsInput{Mine: true},
			assert: func(t *testing.T, out listProjectsOutput, err error) {
				require.NoError(t, err)
				require.Len(t, out.Projects, 1)
				require.Equal(t, testProject, out.Projects[0].Name)
			},
		},
		{
			name: "only the user's, without an identity",
			in:   listProjectsInput{Mine: true},
			assert: func(t *testing.T, out listProjectsOutput, err error) {
				require.NoError(t, err)
				require.Empty(t, out.Projects)
			},
		},
	}
	tl := newTestTools(t)
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if testCase.identity != nil {
				ctx = user.ContextWithIdentity(ctx, testCase.identity)
			}
			_, out, err := tl.listProjects(ctx, nil, testCase.in)
			testCase.assert(t, out, err)
		})
	}
}

func Test_tools_getProject(t *testing.T) {
	t.Parallel()
	tl := newTestTools(t)

	_, _, err := tl.getProject(t.Context(), nil, getProjectInput{})
	requireBadRequest(t, err)

	_, _, err = tl.getProject(t.Context(), nil, getProjectInput{Project: "missing"})
	require.True(t, apierrors.IsNotFound(err))

	res, _, err := tl.getProject(t.Context(), nil, getProjectInput{Project: testProject})
	require.NoError(t, err)
	require.Equal(t, testProject, objectFrom[kargoapi.Project](t, res).Name)
}

func Test_tools_listWarehouses(t *testing.T) {
	t.Parallel()
	tl := newTestTools(t)

	_, _, err := tl.listWarehouses(t.Context(), nil, listWarehousesInput{})
	requireBadRequest(t, err)

	_, out, err := tl.listWarehouses(
		t.Context(),
		nil,
		listWarehousesInput{Project: testProject},
	)
	require.NoError(t, err)
	require.Equal(
		t,
		[]warehouseSummary{{
			Name: "wh",
			Subscriptions: []string{
				"image ghcr.io/example/app",
				"git https://github.com/example/repo",
				"chart https://charts.example.com app",
				"custom thing",
			},
			LastFreight: "f2",
		}},
		out.Warehouses,
	)
}

func Test_tools_getWarehouse(t *testing.T) {
	t.Parallel()
	tl := newTestTools(t)

	_, _, err := tl.getWarehouse(t.Context(), nil, getWarehouseInput{Project: testProject})
	requireBadRequest(t, err)

	res, _, err := tl.getWarehouse(
		t.Context(),
		nil,
		getWarehouseInput{Project: testProject, Name: "wh"},
	)
	require.NoError(t, err)
	require.Equal(t, "wh", objectFrom[kargoapi.Warehouse](t, res).Name)
}

func Test_tools_listStages(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		in     listStagesInput
		assert func(*testing.T, listStagesOutput, error)
	}{
		{
			name: "no Project",
			in:   listStagesInput{},
			assert: func(t *testing.T, _ listStagesOutput, err error) {
				requireBadRequest(t, err)
			},
		},
		{
			name: "all Stages",
			in:   listStagesInput{Project: testProject},
			assert: func(t *testing.T, out listStagesOutput, err error) {
				require.NoError(t, err)
				require.Len(t, out.Stages, 3)
				require.Equal(t, "other", out.Stages[0].Name)
				require.Equal(t, "prod", out.Stages[1].Name)
				require.Equal(
					t,
					[]freightOrigin{{
						Origin:         "Warehouse/wh",
						UpstreamStages: []string{"test"},
					}},
					out.Stages[1].FreightOrigins,
				)
				require.Equal(
					t,
					stageSummary{
						Name:   "test",
						Health: "Healthy",
						FreightOrigins: []freightOrigin{{
							Origin: "Warehouse/wh",
							Direct: true,
						}},
						CurrentFreight: []freightRef{{
							Name:   "f1",
							Origin: "Warehouse/wh",
						}},
						LastPromotion: &promotionRef{
							Name:       "p1",
							Freight:    "f1",
							Phase:      "Succeeded",
							FinishedAt: "2026-12-01T12:00:00Z",
						},
					},
					out.Stages[2],
				)
			},
		},
		{
			name: "filtered by Warehouse",
			in:   listStagesInput{Project: testProject, Warehouse: "other-wh"},
			assert: func(t *testing.T, out listStagesOutput, err error) {
				require.NoError(t, err)
				require.Len(t, out.Stages, 1)
				require.Equal(t, "other", out.Stages[0].Name)
			},
		},
	}
	tl := newTestTools(t)
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			_, out, err := tl.listStages(t.Context(), nil, testCase.in)
			testCase.assert(t, out, err)
		})
	}
}

func Test_tools_getStage(t *testing.T) {
	t.Parallel()
	tl := newTestTools(t)

	_, _, err := tl.getStage(t.Context(), nil, getStageInput{Project: testProject})
	requireBadRequest(t, err)

	_, _, err = tl.getStage(
		t.Context(),
		nil,
		getStageInput{Project: testProject, Name: "missing"},
	)
	require.True(t, apierrors.IsNotFound(err))

	res, _, err := tl.getStage(
		t.Context(),
		nil,
		getStageInput{Project: testProject, Name: "test"},
	)
	require.NoError(t, err)
	require.Equal(t, "test", objectFrom[kargoapi.Stage](t, res).Name)
}

func Test_tools_listFreight(t *testing.T) {
	t.Parallel()
	names := func(out listFreightOutput) []string {
		n := make([]string, 0, len(out.Freight))
		for _, f := range out.Freight {
			n = append(n, f.Name)
		}
		return n
	}
	testCases := []struct {
		name   string
		in     listFreightInput
		assert func(*testing.T, listFreightOutput, error)
	}{
		{
			name: "no Project",
			in:   listFreightInput{},
			assert: func(t *testing.T, _ listFreightOutput, err error) {
				requireBadRequest(t, err)
			},
		},
		{
			name: "all Freight, newest first",
			in:   listFreightInput{Project: testProject},
			assert: func(t *testing.T, out listFreightOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, 3, out.Total)
				require.Equal(t, []string{"f3", "f2", "f1"}, names(out))
				require.Equal(
					t,
					freightSummary{
						Name:      "f1",
						Alias:     "frozen-fox",
						Origin:    "Warehouse/wh",
						CreatedAt: "2026-12-01T12:01:00Z",
						Images:    []string{"ghcr.io/example/app:v1.0.0@sha256:abc"},
						Commits: []string{
							"https://github.com/example/repo@deadbeef (tag v1.0.0)",
						},
						Charts:      []string{"https://charts.example.com/app:1.0.0"},
						Artifacts:   []string{"custom thing 42"},
						CurrentlyIn: []string{"test"},
						VerifiedIn:  []string{"test"},
						ApprovedFor: []string{"prod"},
					},
					out.Freight[2],
				)
			},
		},
		{
			name: "filtered by Warehouse",
			in:   listFreightInput{Project: testProject, Warehouse: "wh"},
			assert: func(t *testing.T, out listFreightOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, []string{"f2", "f1"}, names(out))
			},
		},
		{
			name: "filtered by Stage",
			in:   listFreightInput{Project: testProject, Stage: "test"},
			assert: func(t *testing.T, out listFreightOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, []string{"f1"}, names(out))
			},
		},
		{
			name: "limited",
			in:   listFreightInput{Project: testProject, Limit: 1},
			assert: func(t *testing.T, out listFreightOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, 3, out.Total)
				require.Equal(t, []string{"f3"}, names(out))
			},
		},
	}
	tl := newTestTools(t)
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			_, out, err := tl.listFreight(t.Context(), nil, testCase.in)
			testCase.assert(t, out, err)
		})
	}
}

func Test_tools_getFreight(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name string
		// objects replace the test Project's objects, when set.
		objects []client.Object
		in      getFreightInput
		assert  func(*testing.T, *sdk.CallToolResult, error)
	}{
		{
			name: "no name",
			in:   getFreightInput{Project: testProject},
			assert: func(t *testing.T, _ *sdk.CallToolResult, err error) {
				requireBadRequest(t, err)
			},
		},
		{
			name: "by name",
			in:   getFreightInput{Project: testProject, Name: "f1"},
			assert: func(t *testing.T, res *sdk.CallToolResult, err error) {
				require.NoError(t, err)
				freight := objectFrom[kargoapi.Freight](t, res)
				require.Equal(t, "f1", freight.Name)
				// Metadata of no use to a reader is trimmed.
				require.Nil(t, freight.ManagedFields)
				require.Equal(t, map[string]string{"keep": "me"}, freight.Annotations)
			},
		},
		{
			name: "by alias",
			in:   getFreightInput{Project: testProject, Name: "frozen-fox"},
			assert: func(t *testing.T, res *sdk.CallToolResult, err error) {
				require.NoError(t, err)
				require.Equal(t, "f1", objectFrom[kargoapi.Freight](t, res).Name)
			},
		},
		{
			name: "neither name nor alias",
			in:   getFreightInput{Project: testProject, Name: "missing"},
			assert: func(t *testing.T, _ *sdk.CallToolResult, err error) {
				requireStatus(t, err, http.StatusNotFound)
			},
		},
		{
			name: "alias shared by more than one piece of Freight",
			objects: []client.Object{
				&kargoapi.Freight{ObjectMeta: aliased(createdAt("f1", 1), "twin")},
				&kargoapi.Freight{ObjectMeta: aliased(createdAt("f2", 2), "twin")},
			},
			in: getFreightInput{Project: testProject, Name: "twin"},
			assert: func(t *testing.T, _ *sdk.CallToolResult, err error) {
				requireStatus(t, err, http.StatusConflict)
				require.ErrorContains(t, err, "f1, f2")
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			tl := newTestTools(t)
			if testCase.objects != nil {
				tl = &tools{client: newTestClient(t, testCase.objects...)}
			}
			res, _, err := tl.getFreight(t.Context(), nil, testCase.in)
			testCase.assert(t, res, err)
		})
	}
}

// aliased returns meta with the label that gives Freight an alias.
func aliased(meta metav1.ObjectMeta, alias string) metav1.ObjectMeta {
	meta.Labels = map[string]string{kargoapi.LabelKeyAlias: alias}
	return meta
}

func Test_tools_listPromotions(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		in     listPromotionsInput
		assert func(*testing.T, listPromotionsOutput, error)
	}{
		{
			name: "no Project",
			in:   listPromotionsInput{},
			assert: func(t *testing.T, _ listPromotionsOutput, err error) {
				requireBadRequest(t, err)
			},
		},
		{
			name: "all Promotions, newest first",
			in:   listPromotionsInput{Project: testProject},
			assert: func(t *testing.T, out listPromotionsOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, 3, out.Total)
				require.Equal(
					t,
					[]promotionSummary{
						{
							Name:      "p3",
							Stage:     "test",
							Freight:   "f2",
							Phase:     "Failed",
							Message:   "step 2 failed",
							CreatedAt: "2026-12-01T12:03:00Z",
						},
						{
							Name:      "p2",
							Stage:     "prod",
							Freight:   "f1",
							Phase:     "Running",
							CreatedAt: "2026-12-01T12:02:00Z",
						},
						{
							Name:       "p1",
							Stage:      "test",
							Freight:    "f1",
							Phase:      "Succeeded",
							CreatedAt:  "2026-12-01T12:01:00Z",
							FinishedAt: "2026-12-01T12:02:00Z",
						},
					},
					out.Promotions,
				)
			},
		},
		{
			name: "filtered by Stage and limited",
			in:   listPromotionsInput{Project: testProject, Stage: "test", Limit: 1},
			assert: func(t *testing.T, out listPromotionsOutput, err error) {
				require.NoError(t, err)
				require.Equal(t, 2, out.Total)
				require.Len(t, out.Promotions, 1)
				require.Equal(t, "p3", out.Promotions[0].Name)
			},
		},
	}
	tl := newTestTools(t)
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			_, out, err := tl.listPromotions(t.Context(), nil, testCase.in)
			testCase.assert(t, out, err)
		})
	}
}

func Test_tools_getPromotion(t *testing.T) {
	t.Parallel()
	tl := newTestTools(t)

	_, _, err := tl.getPromotion(t.Context(), nil, getPromotionInput{Project: testProject})
	requireBadRequest(t, err)

	res, _, err := tl.getPromotion(
		t.Context(),
		nil,
		getPromotionInput{Project: testProject, Name: "p2"},
	)
	require.NoError(t, err)
	require.Equal(t, "p2", objectFrom[kargoapi.Promotion](t, res).Name)
}

func Test_limit(t *testing.T) {
	t.Parallel()
	items := make([]int, defaultListLimit+5)
	require.Len(t, limit(items, 0), defaultListLimit)
	require.Len(t, limit(items, -1), defaultListLimit)
	require.Len(t, limit(items, 3), 3)
	require.Len(t, limit(items, 100), len(items))
}

// TestTools_overMCP calls every tool through the SDK, which validates each
// tool's input and output against the schemas it infers for them, so that a
// result a client would reject is caught here.
func TestTools_overMCP(t *testing.T) {
	t.Parallel()
	server := sdk.NewServer(&sdk.Implementation{Name: "test"}, nil)
	registerTools(server, newTestClient(t, newTestObjects(t)...))
	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).
		Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	project := map[string]any{"project": testProject}
	with := func(key string, value any) map[string]any {
		return map[string]any{"project": testProject, key: value}
	}
	calls := []struct {
		tool string
		args map[string]any
		// structured is whether the result carries structured content, which
		// only summaries, having an output schema, do. A full resource is sent
		// once, as text.
		structured bool
	}{
		{tool: "list_projects", args: map[string]any{"mine": false}, structured: true},
		{tool: "get_project", args: project},
		{tool: "list_warehouses", args: project, structured: true},
		{tool: "get_warehouse", args: with("name", "wh")},
		{tool: "list_stages", args: project, structured: true},
		{tool: "get_stage", args: with("name", "test")},
		{tool: "list_freight", args: with("limit", 2), structured: true},
		{tool: "get_freight", args: with("name", "frozen-fox")},
		{tool: "list_promotions", args: with("stage", "test"), structured: true},
		{tool: "get_promotion", args: with("name", "p1")},
	}
	for _, call := range calls {
		t.Run(call.tool, func(t *testing.T) {
			res, err := session.CallTool(
				t.Context(),
				&sdk.CallToolParams{Name: call.tool, Arguments: call.args},
			)
			require.NoError(t, err)
			require.False(t, res.IsError, "%s: %v", call.tool, res.Content)
			obj := map[string]any{}
			require.NoError(t, json.Unmarshal(textContent(t, res), &obj))
			require.NotEmpty(t, obj)
			if call.structured {
				require.NotNil(t, res.StructuredContent)
			} else {
				require.Nil(t, res.StructuredContent)
			}
		})
	}

	t.Run("tool error", func(t *testing.T) {
		res, err := session.CallTool(t.Context(), &sdk.CallToolParams{
			Name:      "get_stage",
			Arguments: with("name", "missing"),
		})
		require.NoError(t, err)
		require.True(t, res.IsError)
		require.Contains(t, string(textContent(t, res)), "not found")
	})
}
