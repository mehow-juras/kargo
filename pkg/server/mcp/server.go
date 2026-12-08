// Package mcp serves Kargo's Model Context Protocol (MCP) endpoint, through
// which AI assistants and agents can query Kargo on behalf of a user.
//
// The endpoint is part of the API server and is authenticated and authorized
// exactly as the REST API is: a request carries the same bearer token the UI
// or CLI would send, it is resolved to a user.Identity by the same
// authn.Authenticator, and every read goes through the API server's
// authorizing Kubernetes client, so a user sees through MCP precisely what
// they could see through the UI.
//
// Every tool is read-only. Tools are handed only a client.Reader, so none can
// write, and each declares itself read-only to clients.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kargoapi "github.com/akuity/kargo/api/v1alpha1"
	libhttp "github.com/akuity/kargo/pkg/http"
	"github.com/akuity/kargo/pkg/logging"
	"github.com/akuity/kargo/pkg/server/auth/authn"
	"github.com/akuity/kargo/pkg/server/oidc"
	"github.com/akuity/kargo/pkg/server/user"
	versionpkg "github.com/akuity/kargo/pkg/x/version"
)

const (
	// Path is the path, relative to the API server's base path, at which the
	// MCP endpoint is served.
	Path = "/mcp"
	// MetadataPath is the path, relative to the API server's base path, at
	// which the OAuth 2.0 protected resource metadata (RFC 9728) for the MCP
	// endpoint is served. MCP clients read it to learn which authorization
	// server issues tokens for the endpoint.
	MetadataPath = "/.well-known/oauth-protected-resource" + Path

	// maxRequestBodyBytes matches the limit the REST API applies to most of
	// its routes. No MCP request a read-only server handles comes close.
	maxRequestBodyBytes = 1 << 20

	// identityExtraKey is the key under which the authenticated user.Identity
	// travels in the SDK's auth.TokenInfo, which is the only channel the SDK
	// offers from the HTTP request to the handlers of the messages it carries.
	identityExtraKey = "kargo.akuity.io/identity"

	serverInstructions = "Kargo promotes Freight (versioned bundles of " +
		"artifacts such as container images, Git commits and Helm charts) " +
		"through a pipeline of Stages. Warehouses discover new artifacts and " +
		"produce Freight; Promotions record a piece of Freight moving into " +
		"a Stage. Projects are tenancy boundaries and every other resource " +
		"belongs to one. Start with list_projects, then list_stages to see a " +
		"Project's pipeline. All tools are read-only and return only what " +
		"the authenticated user is permitted to see."
)

// errInternal is what a client is told about any failure it did not cause.
// The failure itself is logged. Like the REST API, the MCP endpoint must not
// disclose details of a broken control plane to clients.
var errInternal = errors.New("internal server error")

// Options configures the MCP endpoint.
type Options struct {
	// Authenticator resolves the bearer token of each request to the identity
	// behind it. It should be the same Authenticator the REST API uses.
	Authenticator authn.Authenticator
	// Client reads Kargo resources. It must be the API server's authorizing
	// client, which reviews the access of the identity bound to each request's
	// context before reading anything.
	Client client.Reader
	// ResourceMetadataURL is the absolute URL of the endpoint's OAuth 2.0
	// protected resource metadata. When set, it is advertised to clients that
	// fail to authenticate, so they can discover where to obtain a token.
	ResourceMetadataURL string
}

// NewHandler returns an http.Handler serving the MCP endpoint over the
// streamable HTTP transport.
//
// The handler is stateless: every request stands alone and no session is kept
// between requests, so any API server replica can answer any request without
// session affinity.
func NewHandler(ctx context.Context, opts Options) http.Handler {
	logger := logging.LoggerFromContext(ctx)
	server := newServer(logger, opts.Client)
	handler := sdk.NewStreamableHTTPHandler(
		func(*http.Request) *sdk.Server { return server },
		&sdk.StreamableHTTPOptions{
			Stateless:           true,
			JSONResponse:        true,
			MaxRequestBodyBytes: maxRequestBodyBytes,
			// The SDK's DNS rebinding protection refuses requests that arrive on
			// a loopback address with any other Host, which is how a proxy in
			// the API server's own Pod forwards them. It exists for MCP servers
			// that run on a user's machine without authentication. This one
			// authenticates every request before it gets this far, which a page
			// rebound to it cannot do, and the REST API it sits beside has no
			// such check.
			DisableLocalhostProtection: true,
		},
	)
	return auth.RequireBearerToken(
		newTokenVerifier(logger, opts.Authenticator),
		&auth.RequireBearerTokenOptions{
			ResourceMetadataURL: opts.ResourceMetadataURL,
			// Each authn.Authenticator enforces the expiry of the tokens it
			// verifies, where they have one. Some, such as the tokens of the
			// ServiceAccounts behind Kargo API tokens, never expire.
			AllowMissingExpiration: true,
		},
	)(handler)
}

// newServer returns the MCP server with every tool registered.
func newServer(logger *logging.Logger, c client.Reader) *sdk.Server {
	server := sdk.NewServer(
		&sdk.Implementation{
			Name:    "kargo",
			Title:   "Kargo",
			Version: versionpkg.GetVersion().Version,
		},
		&sdk.ServerOptions{Instructions: serverInstructions},
	)
	// The only receiving middleware, so it wraps everything the SDK does to
	// handle a request, including calling the tools.
	server.AddReceivingMiddleware(withIdentityAndRecovery(logger))
	registerTools(server, c)
	return server
}

// newTokenVerifier adapts an authn.Authenticator to the SDK's TokenVerifier.
// A rejected token is reported as auth.ErrInvalidToken, which the SDK answers
// with a 401 and a WWW-Authenticate challenge. Any other failure is logged
// and answered with an opaque 500, as the REST API does. As in the REST API's
// request log, a refusal is logged at info level, because it is the first
// thing anyone looks for when a user reports being unable to connect.
func newTokenVerifier(
	logger *logging.Logger,
	authenticator authn.Authenticator,
) auth.TokenVerifier {
	return func(
		ctx context.Context,
		rawToken string,
		_ *http.Request,
	) (*auth.TokenInfo, error) {
		id, ok, err := authenticator.Authenticate(ctx, rawToken)
		if err != nil {
			if errors.Is(err, authn.ErrInvalidToken) {
				logger.Info("refused MCP request", "error", err.Error())
				return nil, auth.ErrInvalidToken
			}
			logger.Error(err, "error authenticating MCP request")
			return nil, errInternal
		}
		if !ok {
			logger.Info("refused MCP request: token not recognized")
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{
			UserID: id.Actor(),
			Extra:  map[string]any{identityExtraKey: id},
		}, nil
	}
}

// withIdentityAndRecovery returns SDK middleware that binds the identity the
// request was authenticated as to the context handlers receive, where the
// authorizing client looks for it; records each tool call; and turns a panic
// into an error. Without the latter, a panic in a tool would take down the
// API server, since the SDK does not recover from them.
func withIdentityAndRecovery(logger *logging.Logger) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(
			ctx context.Context,
			method string,
			req sdk.Request,
		) (res sdk.Result, err error) {
			// Deferred first, so that it recovers from a panic anywhere below.
			// It reads reqLogger when it runs, by which time it has been
			// enriched.
			start := time.Now()
			reqLogger := logger.WithValues("method", method)
			defer func() {
				if r := recover(); r != nil {
					reqLogger.Error(
						fmt.Errorf("panic: %v", r),
						"recovered from panic handling MCP request",
					)
					res, err = nil, errInternal
					return
				}
				logResult(reqLogger, time.Since(start), res, err)
			}()

			actor := kargoapi.EventActorUnknown
			if id, ok := identityFromRequest(req); ok {
				ctx = user.ContextWithIdentity(ctx, id)
				actor = id.Actor()
			}
			reqLogger = reqLogger.WithValues("actor", actor)
			// A request need not carry params, so a typed nil is possible.
			params, _ := req.GetParams().(*sdk.CallToolParamsRaw)
			if params != nil {
				reqLogger = reqLogger.WithValues("tool", params.Name)
			}
			ctx = logging.ContextWithLogger(ctx, reqLogger)
			return next(ctx, method, req)
		}
	}
}

// logResult records how a request went. As in the REST API's request log, a
// server error is recorded at error level and everything else, including a
// client's mistake such as calling an unknown tool, at debug level. A tool
// that fails, e.g. because a resource was not found, has still been handled.
func logResult(
	logger *logging.Logger,
	duration time.Duration,
	res sdk.Result,
	err error,
) {
	logger = logger.WithValues("duration", duration.String())
	var rpcErr *jsonrpc.Error
	switch {
	case err == nil:
		logger.Debug("handled MCP request", "toolError", isToolError(res))
	case errors.As(err, &rpcErr) && rpcErr.Code != jsonrpc.CodeInternalError:
		logger.Debug("refused MCP request", "error", err.Error())
	default:
		logger.Error(err, "error handling MCP request")
	}
}

// identityFromRequest returns the identity the request was authenticated as.
func identityFromRequest(req sdk.Request) (user.Identity, bool) {
	extra := req.GetExtra()
	if extra == nil || extra.TokenInfo == nil {
		return nil, false
	}
	id, ok := extra.TokenInfo.Extra[identityExtraKey].(user.Identity)
	return id, ok && id != nil
}

// isToolError reports whether res is the result of a tool call that failed.
func isToolError(res sdk.Result) bool {
	toolRes, ok := res.(*sdk.CallToolResult)
	return ok && toolRes != nil && toolRes.IsError
}

// clientError returns the error a tool reports to its caller. As in the REST
// API's error-handling middleware, an error carrying a client-facing status
// (a libhttp.HTTPError other than a 500, or a Kubernetes status error such as
// NotFound or Forbidden) is reported as is, and anything else is logged and
// reported as an opaque internal error.
func clientError(ctx context.Context, err error) error {
	var httpErr *libhttp.HTTPError
	if errors.As(err, &httpErr) && httpErr.Code() != http.StatusInternalServerError {
		return err
	}
	var statusErr *apierrors.StatusError
	if errors.As(err, &statusErr) {
		return err
	}
	logging.LoggerFromContext(ctx).Error(err, "error handling MCP tool call")
	return errInternal
}

// NewMetadataHandler returns an http.Handler serving the OAuth 2.0 protected
// resource metadata (RFC 9728) of the MCP endpoint at resourceURL. It names
// the OpenID Connect identity provider Kargo is configured with as the
// authorization server, so an MCP client can obtain a token from it the same
// way the UI and CLI do: with the authorization code flow and PKCE.
func NewMetadataHandler(resourceURL string, oidcCfg oidc.Config) http.Handler {
	scopes := make(
		[]string,
		0,
		len(oidcCfg.DefaultScopes)+len(oidcCfg.AdditionalScopes),
	)
	scopes = append(scopes, oidcCfg.DefaultScopes...)
	scopes = append(scopes, oidcCfg.AdditionalScopes...)
	return auth.ProtectedResourceMetadataHandler(
		&oauthex.ProtectedResourceMetadata{
			Resource:               resourceURL,
			AuthorizationServers:   []string{oidcCfg.IssuerURL},
			ScopesSupported:        scopes,
			BearerMethodsSupported: []string{"header"},
			ResourceName:           "Kargo",
		},
	)
}

// NewDisabledHandler returns an http.Handler that answers every request with
// a 501, saying that the MCP endpoint is not enabled. It is served in the
// endpoint's place when the feature is off, so that a client is told why it
// cannot connect rather than being served the UI.
func NewDisabledHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		libhttp.WriteErrorJSON(
			w,
			libhttp.ErrorStr(
				"MCP server is not enabled",
				http.StatusNotImplemented,
			),
		)
	})
}
