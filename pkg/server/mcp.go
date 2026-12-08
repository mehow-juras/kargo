package server

import (
	"context"
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/akuity/kargo/pkg/logging"
	"github.com/akuity/kargo/pkg/server/auth/authn"
	"github.com/akuity/kargo/pkg/server/mcp"
)

// wellKnownPathPrefix is the prefix of the paths at which OAuth 2.0 and OpenID
// Connect clients look for metadata (RFC 8615).
const wellKnownPathPrefix = "/.well-known/"

// registerMCP registers the Model Context Protocol (MCP) endpoint on mux, or,
// when the feature is not enabled, a handler that says so in its place.
//
// The endpoint authenticates each request with authenticator, which must be
// the one the REST API uses, and reads through the same authorizing client, so
// it grants nobody anything they could not already see through the REST API.
//
// When an OpenID Connect identity provider is configured and the server knows
// its own URL, the endpoint's OAuth 2.0 protected resource metadata is served
// too. It names the identity provider as the authorization server, so that
// MCP clients can sign users in the way the UI and CLI do.
func (s *server) registerMCP(
	ctx context.Context,
	mux *http.ServeMux,
	authenticator authn.Authenticator,
) {
	if !s.cfg.MCPServerEnabled {
		mux.Handle(mcp.Path, mcp.NewDisabledHandler())
		return
	}
	logger := logging.LoggerFromContext(ctx)

	// Requests for metadata the server does not have must not fall through to
	// the dashboard, which would answer them with its index page. An MCP client
	// looking for the identity provider's metadata tries the well-known paths
	// at the root of the provider's host before the provider's own. When the
	// provider is the Dex server behind this one, that host is this server's,
	// and the client gives up on a response that is not JSON. A 404 sends it
	// on to the next path instead.
	mux.Handle(wellKnownPathPrefix, http.NotFoundHandler())

	var metadataURL string
	if s.cfg.OIDCConfig != nil && s.cfg.BaseURL != "" {
		metadataURL = s.cfg.BaseURL + mcp.MetadataPath
		mux.Handle(
			mcp.MetadataPath,
			mcp.NewMetadataHandler(s.cfg.BaseURL+mcp.Path, *s.cfg.OIDCConfig),
		)
	} else {
		logger.Info(
			"MCP endpoint is enabled without OAuth discovery, which requires " +
				"OpenID Connect and API_SERVER_BASE_URL to be configured; " +
				"MCP clients must be given a bearer token",
		)
	}

	handler := mcp.NewHandler(ctx, mcp.Options{
		Authenticator:       authenticator,
		Client:              s.client,
		ResourceMetadataURL: metadataURL,
	})
	if s.cfg.TracingEnabled {
		handler = otelhttp.NewHandler(handler, "kargo-mcp")
	}
	mux.Handle(mcp.Path, handler)
	logger.Info("MCP endpoint is enabled", "path", mcp.Path)
}
