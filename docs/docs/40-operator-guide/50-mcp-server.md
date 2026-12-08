---
sidebar_label: MCP Server
description: Let AI assistants and agents read Kargo through its Model Context Protocol endpoint.
---

# MCP Server

Kargo's API server can serve a
[Model Context Protocol (MCP)](https://modelcontextprotocol.io/) endpoint.
Through it, AI assistants and agents, such as Claude, Cursor or VS Code, can
answer questions about a user's Projects: what a Stage is running, which
Freight is waiting for approval, or why a Promotion failed.

:::note

This feature is experimental and disabled by default. Its tools and settings
may change in future releases.

:::

The endpoint is **read-only**. It has no tools that create, change or delete
anything, whatever the permissions of the user connecting to it.

## Enabling the Endpoint

When installing Kargo with Helm, set `api.mcp.enabled` to `true`:

```yaml
api:
  mcp:
    enabled: true
```

The endpoint is then served at `/mcp`, relative to the API server's URL.
For example, if `api.host` is `kargo.example.com`, MCP clients connect to
`https://kargo.example.com/mcp`. If `api.basePath` is set, it comes first,
e.g. `https://kargo.example.com/kargo/mcp`.

While the endpoint is disabled, it answers every request with
`501 Not Implemented`.

## Authentication and Authorization

The endpoint accepts exactly the bearer tokens the rest of Kargo's API does,
and it checks them the same way. Every read is then authorized as the user who
presented the token, just as it would be in the dashboard or CLI. A user sees
nothing through MCP that they could not already see in the dashboard.

There are two ways for an MCP client to get a token.

### Signing In With SSO

When [OpenID Connect](./40-security/20-openid-connect/index.md) is enabled,
the endpoint publishes
[OAuth 2.0 protected resource metadata](https://datatracker.ietf.org/doc/html/rfc9728)
at `/.well-known/oauth-protected-resource/mcp`. It names Kargo's identity
provider as the authorization server, so MCP clients that support OAuth can
sign users in the same way the CLI does: with the authorization code flow and
PKCE.

Kargo's identity provider normally doesn't support dynamic client
registration, so MCP clients must be configured with a client ID. Use the
CLI's client:

* With the Dex server that comes with Kargo, the client ID is
  `<api.host>-cli`, e.g. `kargo.example.com-cli`. Dex accepts any redirect
  URI on `localhost` for this client, which is what most MCP clients use.

* With any other identity provider, use the client ID you set as
  `api.oidc.cliClientID`, and register the redirect URI your MCP client uses
  with your identity provider.

:::note

MCP clients send the identity provider's _access token_ to Kargo, while the
dashboard and CLI send the _ID token_. Kargo accepts an access token only if it
is a JWT issued by the configured issuer for one of Kargo's client IDs. Dex
issues such access tokens. If your identity provider's access tokens are opaque
or are issued for another audience, use an API token instead.

:::

### Using an API Token

Any client can send a token in the `Authorization` header instead. This suits
agents that run without a user, such as in CI. Create an
[API token](./40-security/35-api-tokens.md) for a role with only the
permissions the agent needs, and configure the MCP client with it. For
example, many MCP clients accept a configuration like this:

```json
{
  "mcpServers": {
    "kargo": {
      "type": "http",
      "url": "https://kargo.example.com/mcp",
      "headers": {
        "Authorization": "Bearer <token>"
      }
    }
  }
}
```

The API server's logs attribute each tool call to the same actor as any other
request made with the token: its role's ServiceAccount.

## Tools

| Tool | Description |
|------|-------------|
| `list_projects` | Lists Projects, with their readiness and counts of Warehouses and Stages. |
| `get_project` | Gets a `Project` resource. |
| `list_warehouses` | Lists a Project's Warehouses, with their subscriptions and the Freight each produced last. |
| `get_warehouse` | Gets a `Warehouse` resource. |
| `list_stages` | Lists a Project's Stages, with where each requests Freight from, its health, its current Freight and its latest Promotion. |
| `get_stage` | Gets a `Stage` resource. |
| `list_freight` | Lists a Project's Freight, newest first, optionally only from one Warehouse or in use by one Stage. |
| `get_freight` | Gets a `Freight` resource, by name or alias. |
| `list_promotions` | Lists a Project's Promotions, newest first, optionally only to one Stage. |
| `get_promotion` | Gets a `Promotion` resource, including the outcome of each step. |

## Operational Notes

* The endpoint keeps no sessions. Any API server replica can answer any
  request, so no session affinity is needed in front of the API server.

* Requests with a missing or invalid token are logged at info level, and
  server errors at error level. Every other request, including each tool call
  and the user who made it, is logged at debug level. The endpoint keeps its
  own log, so `api.requestLog` settings do not apply to it.
