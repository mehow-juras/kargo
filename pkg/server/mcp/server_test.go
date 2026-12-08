package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	libhttp "github.com/akuity/kargo/pkg/http"
	"github.com/akuity/kargo/pkg/logging"
	"github.com/akuity/kargo/pkg/server/auth/authn"
	"github.com/akuity/kargo/pkg/server/oidc"
	"github.com/akuity/kargo/pkg/server/user"
)

// authenticatorFunc adapts a function to the authn.Authenticator interface.
type authenticatorFunc func(
	ctx context.Context,
	rawToken string,
) (user.Identity, bool, error)

func (f authenticatorFunc) Authenticate(
	ctx context.Context,
	rawToken string,
) (user.Identity, bool, error) {
	return f(ctx, rawToken)
}

// identityRecorder is a client.Reader that records the identity bound to the
// context of every read before delegating it.
type identityRecorder struct {
	client.Reader
	mu         sync.Mutex
	identities []user.Identity
}

func (r *identityRecorder) record(ctx context.Context) {
	id, _ := user.IdentityFromContext(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.identities = append(r.identities, id)
}

func (r *identityRecorder) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	r.record(ctx)
	return r.Reader.Get(ctx, key, obj, opts...)
}

func (r *identityRecorder) List(
	ctx context.Context,
	list client.ObjectList,
	opts ...client.ListOption,
) error {
	r.record(ctx)
	return r.Reader.List(ctx, list, opts...)
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, kargoapi.AddToScheme(scheme))
	return scheme
}

func newTestClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(newTestScheme(t)).
		WithObjects(objs...).
		Build()
}

func Test_newTokenVerifier(t *testing.T) {
	t.Parallel()
	testIdentity := user.OIDCUser{UsernameClaim: "email", Username: "a@b.c"}
	testCases := []struct {
		name          string
		authenticator authenticatorFunc
		assert        func(*testing.T, *auth.TokenInfo, error)
	}{
		{
			name: "token rejected",
			authenticator: func(context.Context, string) (user.Identity, bool, error) {
				return nil, true, fmt.Errorf("%w: bad signature", authn.ErrInvalidToken)
			},
			assert: func(t *testing.T, info *auth.TokenInfo, err error) {
				require.ErrorIs(t, err, auth.ErrInvalidToken)
				// The reason stays in the logs.
				require.NotContains(t, err.Error(), "bad signature")
				require.Nil(t, info)
			},
		},
		{
			name: "token not recognized",
			authenticator: func(context.Context, string) (user.Identity, bool, error) {
				return nil, false, nil
			},
			assert: func(t *testing.T, info *auth.TokenInfo, err error) {
				require.ErrorIs(t, err, auth.ErrInvalidToken)
				require.Nil(t, info)
			},
		},
		{
			name: "token could not be checked",
			authenticator: func(context.Context, string) (user.Identity, bool, error) {
				return nil, true, errors.New("identity provider unreachable")
			},
			assert: func(t *testing.T, info *auth.TokenInfo, err error) {
				// A broken control plane must not look like a bad token, and
				// must not be described to the client.
				require.NotErrorIs(t, err, auth.ErrInvalidToken)
				require.Equal(t, errInternal, err)
				require.Nil(t, info)
			},
		},
		{
			name: "token accepted",
			authenticator: func(context.Context, string) (user.Identity, bool, error) {
				return testIdentity, true, nil
			},
			assert: func(t *testing.T, info *auth.TokenInfo, err error) {
				require.NoError(t, err)
				require.Equal(t, testIdentity.Actor(), info.UserID)
				require.Equal(t, testIdentity, info.Extra[identityExtraKey])
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			verify := newTokenVerifier(logging.NewDiscardLoggerOrDie(), testCase.authenticator)
			info, err := verify(t.Context(), "token", nil)
			testCase.assert(t, info, err)
		})
	}
}

func Test_withIdentityAndRecovery(t *testing.T) {
	t.Parallel()
	testIdentity := user.Admin{}
	testCases := []struct {
		name   string
		req    sdk.Request
		next   sdk.MethodHandler
		assert func(*testing.T, sdk.Result, error)
	}{
		{
			name: "binds the authenticated identity",
			req: &sdk.CallToolRequest{
				Params: &sdk.CallToolParamsRaw{Name: "list_projects"},
				Extra: &sdk.RequestExtra{
					TokenInfo: &auth.TokenInfo{
						Extra: map[string]any{identityExtraKey: testIdentity},
					},
				},
			},
			next: func(ctx context.Context, _ string, _ sdk.Request) (sdk.Result, error) {
				id, ok := user.IdentityFromContext(ctx)
				if !ok || id != testIdentity {
					return nil, errors.New("identity not bound")
				}
				return &sdk.CallToolResult{}, nil
			},
			assert: func(t *testing.T, res sdk.Result, err error) {
				require.NoError(t, err)
				require.NotNil(t, res)
			},
		},
		{
			name: "binds nothing without an authenticated identity",
			req:  &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{}},
			next: func(ctx context.Context, _ string, _ sdk.Request) (sdk.Result, error) {
				if _, ok := user.IdentityFromContext(ctx); ok {
					return nil, errors.New("unexpected identity")
				}
				return &sdk.CallToolResult{}, nil
			},
			assert: func(t *testing.T, _ sdk.Result, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "tolerates a tool call without params",
			req:  &sdk.CallToolRequest{},
			next: func(context.Context, string, sdk.Request) (sdk.Result, error) {
				return &sdk.CallToolResult{}, nil
			},
			assert: func(t *testing.T, _ sdk.Result, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "recovers from a panic",
			req:  &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{}},
			next: func(context.Context, string, sdk.Request) (sdk.Result, error) {
				panic("something went very wrong")
			},
			assert: func(t *testing.T, res sdk.Result, err error) {
				require.Equal(t, errInternal, err)
				require.Nil(t, res)
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			handler := withIdentityAndRecovery(logging.NewDiscardLoggerOrDie())(testCase.next)
			var (
				res sdk.Result
				err error
			)
			require.NotPanics(t, func() {
				res, err = handler(t.Context(), "tools/call", testCase.req)
			})
			testCase.assert(t, res, err)
		})
	}
}

func Test_clientError(t *testing.T) {
	t.Parallel()
	notFound := apierrors.NewNotFound(
		schema.GroupResource{Group: kargoapi.GroupVersion.Group, Resource: "stages"},
		"test",
	)
	forbidden := apierrors.NewForbidden(
		schema.GroupResource{Group: kargoapi.GroupVersion.Group, Resource: "stages"},
		"test",
		errors.New("not allowed"),
	)
	badRequest := libhttp.ErrorStr("argument \"project\" is required", http.StatusBadRequest)
	testCases := []struct {
		name     string
		err      error
		expected error
	}{
		{
			name:     "Kubernetes not found",
			err:      fmt.Errorf("error getting Stage: %w", notFound),
			expected: fmt.Errorf("error getting Stage: %w", notFound),
		},
		{
			name:     "Kubernetes forbidden",
			err:      forbidden,
			expected: forbidden,
		},
		{
			name:     "client-facing HTTP error",
			err:      badRequest,
			expected: badRequest,
		},
		{
			name:     "internal HTTP error",
			err:      libhttp.ErrorStr("secret detail", http.StatusInternalServerError),
			expected: errInternal,
		},
		{
			name:     "anything else",
			err:      errors.New("secret detail"),
			expected: errInternal,
		},
	}
	ctx := logging.ContextWithLogger(t.Context(), logging.NewDiscardLoggerOrDie())
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, testCase.expected, clientError(ctx, testCase.err))
		})
	}
}

func TestNewHandler(t *testing.T) {
	t.Parallel()
	const (
		validToken  = "valid"
		brokenToken = "broken"
		metadataURL = "https://kargo.example.com" + MetadataPath
	)
	testIdentity := user.OIDCUser{UsernameClaim: "email", Username: "a@b.c"}
	reader := &identityRecorder{
		Reader: newTestClient(
			t,
			&kargoapi.Project{ObjectMeta: metav1.ObjectMeta{Name: "test-project"}},
		),
	}
	authenticator := authenticatorFunc(
		func(_ context.Context, token string) (user.Identity, bool, error) {
			switch token {
			case validToken:
				return testIdentity, true, nil
			case brokenToken:
				return nil, true, errors.New("secret detail")
			default:
				return nil, true, authn.ErrInvalidToken
			}
		},
	)
	handler := NewHandler(
		logging.ContextWithLogger(t.Context(), logging.NewDiscardLoggerOrDie()),
		Options{
			Authenticator:       authenticator,
			Client:              reader,
			ResourceMetadataURL: metadataURL,
		},
	)

	testCases := []struct {
		name  string
		token string
		// loopback is whether the request arrives on a loopback address, as
		// one forwarded by a proxy in the API server's own Pod would.
		loopback bool
		assert   func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name: "no token",
			assert: func(t *testing.T, w *httptest.ResponseRecorder) {
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.Contains(
					t,
					w.Header().Get("WWW-Authenticate"),
					fmt.Sprintf("resource_metadata=%q", metadataURL),
				)
			},
		},
		{
			name:  "invalid token",
			token: "invalid",
			assert: func(t *testing.T, w *httptest.ResponseRecorder) {
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.Contains(
					t,
					w.Header().Get("WWW-Authenticate"),
					`error="invalid_token"`,
				)
			},
		},
		{
			name:  "token could not be checked",
			token: brokenToken,
			assert: func(t *testing.T, w *httptest.ResponseRecorder) {
				require.Equal(t, http.StatusInternalServerError, w.Code)
				require.NotContains(t, w.Body.String(), "secret detail")
			},
		},
		{
			name:     "forwarded by a proxy in the same Pod",
			token:    validToken,
			loopback: true,
			assert: func(t *testing.T, w *httptest.ResponseRecorder) {
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if testCase.loopback {
				ctx = context.WithValue(
					ctx,
					http.LocalAddrContextKey,
					&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080},
				)
			}
			req := httptest.NewRequestWithContext(
				ctx,
				http.MethodPost,
				testEndpoint,
				strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
			)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if testCase.token != "" {
				req.Header.Set("Authorization", "Bearer "+testCase.token)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			testCase.assert(t, w)
		})
	}

	t.Run("valid token", func(t *testing.T) {
		t.Parallel()
		session := connect(t, handler, validToken)

		toolsRes, err := session.ListTools(t.Context(), nil)
		require.NoError(t, err)
		names := make([]string, 0, len(toolsRes.Tools))
		for _, tool := range toolsRes.Tools {
			names = append(names, tool.Name)
			// Every tool must be read-only.
			require.NotNil(t, tool.Annotations, tool.Name)
			require.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
		}
		slices.Sort(names)
		require.Equal(
			t,
			[]string{
				"get_freight",
				"get_project",
				"get_promotion",
				"get_stage",
				"get_warehouse",
				"list_freight",
				"list_projects",
				"list_promotions",
				"list_stages",
				"list_warehouses",
			},
			names,
		)

		callRes, err := session.CallTool(t.Context(), &sdk.CallToolParams{
			Name: "list_projects",
		})
		require.NoError(t, err)
		require.False(t, callRes.IsError)
		out := listProjectsOutput{}
		require.NoError(t, json.Unmarshal(textContent(t, callRes), &out))
		require.Equal(t, []projectSummary{{Name: "test-project"}}, out.Projects)

		// The read was made as the authenticated user.
		reader.mu.Lock()
		defer reader.mu.Unlock()
		require.NotEmpty(t, reader.identities)
		for _, id := range reader.identities {
			require.Equal(t, testIdentity, id)
		}
	})
}

// testEndpoint is the URL MCP clients in these tests address. Nothing listens
// there: handlerTransport hands their requests straight to the handler.
const testEndpoint = "http://kargo.test" + Path

// connect connects an MCP client to the endpoint served by handler,
// authenticating with token.
func connect(t *testing.T, handler http.Handler, token string) *sdk.ClientSession {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil)
	session, err := c.Connect(
		t.Context(),
		&sdk.StreamableClientTransport{
			Endpoint: testEndpoint,
			HTTPClient: &http.Client{
				Transport: handlerTransport{handler: handler, token: token},
			},
			DisableStandaloneSSE: true,
		},
		nil,
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// handlerTransport is an http.RoundTripper that serves each request with a
// handler in-process, adding a bearer token to it first. The endpoint answers
// with JSON rather than streams, so a recorded response is a complete one.
type handlerTransport struct {
	handler http.Handler
	token   string
}

func (h handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+h.token)
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, req)
	return w.Result(), nil
}

// textContent returns the text of the result's only content.
func textContent(t *testing.T, res *sdk.CallToolResult) []byte {
	t.Helper()
	require.Len(t, res.Content, 1)
	text, ok := res.Content[0].(*sdk.TextContent)
	require.True(t, ok)
	return []byte(text.Text)
}

func TestNewMetadataHandler(t *testing.T) {
	t.Parallel()
	handler := NewMetadataHandler(
		"https://kargo.example.com/mcp",
		oidc.Config{
			IssuerURL:        "https://kargo.example.com/dex",
			DefaultScopes:    []string{"openid", "profile", "email"},
			AdditionalScopes: []string{"groups"},
		},
	)
	w := httptest.NewRecorder()
	handler.ServeHTTP(
		w,
		httptest.NewRequest(http.MethodGet, MetadataPath, nil),
	)
	require.Equal(t, http.StatusOK, w.Code)
	metadata := map[string]any{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
	require.Equal(t, "https://kargo.example.com/mcp", metadata["resource"])
	require.Equal(
		t,
		[]any{"https://kargo.example.com/dex"},
		metadata["authorization_servers"],
	)
	require.Equal(
		t,
		[]any{"openid", "profile", "email", "groups"},
		metadata["scopes_supported"],
	)
}

func TestNewDisabledHandler(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	NewDisabledHandler().ServeHTTP(
		w,
		httptest.NewRequest(http.MethodPost, Path, nil),
	)
	require.Equal(t, http.StatusNotImplemented, w.Code)
	require.JSONEq(t, `{"error":"MCP server is not enabled"}`, w.Body.String())
}
