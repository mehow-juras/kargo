package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/akuity/kargo/pkg/logging"
	"github.com/akuity/kargo/pkg/server/auth/authn"
	"github.com/akuity/kargo/pkg/server/config"
	"github.com/akuity/kargo/pkg/server/kubernetes"
	"github.com/akuity/kargo/pkg/server/mcp"
	"github.com/akuity/kargo/pkg/server/oidc"
	"github.com/akuity/kargo/pkg/server/user"
)

// rejectingAuthenticator rejects every token.
type rejectingAuthenticator struct{}

func (rejectingAuthenticator) Authenticate(
	context.Context,
	string,
) (user.Identity, bool, error) {
	return nil, true, authn.ErrInvalidToken
}

func Test_server_registerMCP(t *testing.T) {
	const baseURL = "https://kargo.example.com"
	oidcCfg := &oidc.Config{
		IssuerURL:     baseURL + "/dex",
		ClientID:      "kargo",
		DefaultScopes: []string{"openid"},
	}
	// Where an MCP client looks for the metadata of an authorization server
	// whose issuer URL is oidcCfg.IssuerURL, before looking under it.
	issuerMetadataPaths := []string{
		"/.well-known/oauth-authorization-server/dex",
		"/.well-known/openid-configuration/dex",
	}
	testCases := []struct {
		name   string
		cfg    config.ServerConfig
		assert func(*testing.T, http.Handler)
	}{
		{
			name: "disabled",
			cfg:  config.ServerConfig{OIDCConfig: oidcCfg, BaseURL: baseURL},
			assert: func(t *testing.T, mux http.Handler) {
				w := serve(t, mux, http.MethodPost, mcp.Path)
				require.Equal(t, http.StatusNotImplemented, w.Code)
			},
		},
		{
			name: "enabled without OAuth discovery",
			cfg:  config.ServerConfig{MCPServerEnabled: true},
			assert: func(t *testing.T, mux http.Handler) {
				w := serve(t, mux, http.MethodPost, mcp.Path)
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.NotContains(
					t,
					w.Header().Get("WWW-Authenticate"),
					"resource_metadata",
				)

				// Not answered by the dashboard.
				w = serve(t, mux, http.MethodGet, mcp.MetadataPath)
				require.Equal(t, http.StatusNotFound, w.Code)
			},
		},
		{
			name: "enabled with OAuth discovery",
			cfg: config.ServerConfig{
				MCPServerEnabled: true,
				OIDCConfig:       oidcCfg,
				BaseURL:          baseURL,
			},
			assert: func(t *testing.T, mux http.Handler) {
				w := serve(t, mux, http.MethodPost, mcp.Path)
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.Contains(
					t,
					w.Header().Get("WWW-Authenticate"),
					fmt.Sprintf("resource_metadata=%q", baseURL+mcp.MetadataPath),
				)

				w = serve(t, mux, http.MethodGet, mcp.MetadataPath)
				require.Equal(t, http.StatusOK, w.Code)
				metadata := map[string]any{}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
				require.Equal(t, baseURL+mcp.Path, metadata["resource"])
				require.Equal(
					t,
					[]any{oidcCfg.IssuerURL},
					metadata["authorization_servers"],
				)

				// A client looking for the bundled Dex server's metadata must be
				// sent on to Dex, not served the dashboard.
				for _, path := range issuerMetadataPaths {
					w = serve(t, mux, http.MethodGet, path)
					require.Equal(t, http.StatusNotFound, w.Code, path)
				}
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			ctx := logging.ContextWithLogger(
				t.Context(),
				logging.NewDiscardLoggerOrDie(),
			)
			kubeClient, err := kubernetes.NewClient(
				ctx,
				&rest.Config{},
				kubernetes.ClientOptions{
					SkipAuthorization: true,
					NewInternalClient: func(
						context.Context,
						*rest.Config,
						*runtime.Scheme,
						string,
					) (client.WithWatch, error) {
						return fake.NewClientBuilder().Build(), nil
					},
				},
			)
			require.NoError(t, err)
			s := &server{cfg: testCase.cfg, client: kubeClient}

			// Built as Serve builds it, with the dashboard answering anything
			// nothing else does.
			mux := http.NewServeMux()
			s.registerMCP(ctx, mux, rejectingAuthenticator{})
			mux.Handle("/", newDashboardRequestHandler(
				fstest.MapFS{"index.html": {Data: []byte("<html></html>")}},
				"",
			))
			testCase.assert(t, mux)
		})
	}
}

// serve serves a request with no credentials to handler and returns the
// recorded response.
func serve(
	t *testing.T,
	handler http.Handler,
	method string,
	path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(
		t.Context(),
		method,
		path,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
	)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}
