package mcpapi

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/outpost/internal/agent"

	"github.com/qiangli/outpost/internal/agent/admincore"
	"github.com/qiangli/outpost/internal/agent/conf"
)

// upsertAppIn mirrors admincore.AppUpsertParams with extra schema
// annotations. URL is an alternative to the {scheme, host, port,
// socket} quartet — when set, it wins.
type upsertAppIn struct {
	Name               string   `json:"name" jsonschema:"Logical name; reachable at cloudbox /h/<host>/app/<name>/"`
	Icon               string   `json:"icon,omitempty"`
	URL                string   `json:"url,omitempty" jsonschema:"Single-URL target (http://, https://, tcp://, unix:///, npipe://, egress://, git+https://). Wins over scheme/host/port/socket when set."`
	Scheme             string   `json:"scheme,omitempty" jsonschema:"http|https|tcp|unix|npipe|egress|git"`
	Host               string   `json:"host,omitempty" jsonschema:"Defaults to 127.0.0.1 for TCP schemes; ignored for egress"`
	Port               int      `json:"port,omitempty"`
	Socket             string   `json:"socket,omitempty" jsonschema:"Required for unix/npipe; ignored otherwise"`
	Allow              []string `json:"allow,omitempty" jsonschema:"Per-scheme allowlist: egress destinations (host or *.domain, optional :port) or git repos (owner/repo, owner/*). Empty refuses all"`
	Enabled            bool     `json:"enabled" jsonschema:"Whether the app proxy is mounted live"`
	RequireLogin       bool     `json:"require_login,omitempty" jsonschema:"Require an authenticated, authorized cloudbox user (owner or sharee). Default false."`
	ElevationRequired  bool     `json:"elevation_required,omitempty" jsonschema:"Additionally require OS-password (PAM) elevation. Only meaningful with require_login. Default false."`
	LANOnlyPaths       []string `json:"lan_only_paths,omitempty" jsonschema:"Path prefixes 404'd when X-Forwarded-Prefix is present"`
	IndexPath          string   `json:"index_path,omitempty" jsonschema:"Landing sub-path the cloudbox SPA prepends"`
	TrustCloudIdentity bool     `json:"trust_cloud_identity,omitempty" jsonschema:"Forward cloudbox-vouched identity as Remote-User / Remote-Email"`
	ProfileVariants    bool     `json:"profile_variants,omitempty" jsonschema:"Allow stamped profile variant reads on the matching local console panel. Requires trust_cloud_identity."`
	ExposeTokenSHA256  string   `json:"expose_token_sha256,omitempty" jsonschema:"Hex sha256 (64 chars) of the bearer every caller must send as X-Dhnt-Expose-Token. Set together with expose_expires."`
	ExposeExpires      string   `json:"expose_expires,omitempty" jsonschema:"RFC3339 instant the expose token lapses; enforced per request. Set together with expose_token_sha256."`
	MCPPort            int      `json:"mcp_port,omitempty" jsonschema:"http/https site apps: loopback port of the owner's bashy mcp serve --tools site; mounts <app>/mcp on the same origin"`
}

type listAppsOut struct {
	Apps []conf.AppConfig `json:"apps"`
}

type upsertAppOut struct {
	OK  bool           `json:"ok"`
	App conf.AppConfig `json:"app"`
}

type byNameIn struct {
	Name string `json:"name" jsonschema:"App name"`
}

type setAppEnabledIn struct {
	Name    string `json:"name" jsonschema:"App name"`
	Enabled bool   `json:"enabled" jsonschema:"Whether the proxy gate is open. Flipping false makes the cloudbox-side tile 503 while leaving the upstream container/process untouched."`
}

type okOut struct {
	OK bool `json:"ok"`
}

type rotateTokenOut struct {
	OK                bool   `json:"ok"`
	ProvisioningToken string `json:"provisioning_token"`
}

type ssoSecretOut struct {
	OK        bool   `json:"ok"`
	SSOSecret string `json:"sso_secret"`
}

type suggestionsOut struct {
	Suggestions []admincore.Suggestion `json:"suggestions"`
}

type listHealsOut struct {
	Heals []agent.HealRecord `json:"heals"`
}

func (s *Server) registerAppsTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{Name: "outpost_list_app_heals", Description: "List local app heal records."}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyIn) (*mcp.CallToolResult, listHealsOut, error) {
		rows, err := s.core.ListHeals()
		if err != nil {
			return apiErrResult[listHealsOut](err)
		}
		for i := range rows {
			if rows[i].Before != nil {
				if b, e := json.Marshal(rows[i].Before); e == nil {
					var app conf.AppConfig
					if json.Unmarshal(b, &app) == nil {
						rows[i].Before = admincore.RedactApp(app)
					}
				}
			}
			if rows[i].After != nil {
				if b, e := json.Marshal(rows[i].After); e == nil {
					var app conf.AppConfig
					if json.Unmarshal(b, &app) == nil {
						rows[i].After = admincore.RedactApp(app)
					}
				}
			}
		}
		return nil, listHealsOut{Heals: rows}, nil
	})
	mcp.AddTool(s.mcp, &mcp.Tool{Name: "outpost_undo_app_heal", Description: "Restore the prior app configuration for a reversible heal."}, func(_ context.Context, _ *mcp.CallToolRequest, in struct {
		ID string `json:"id"`
	}) (*mcp.CallToolResult, upsertAppOut, error) {
		app, err := s.core.UndoHeal(in.ID)
		if err != nil {
			return apiErrResult[upsertAppOut](err)
		}
		return nil, upsertAppOut{OK: true, App: admincore.RedactApp(app)}, nil
	})
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_list_apps",
		Description: "List the custom apps registered with this outpost. See also resource outpost://apps for an idempotent fetch.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyIn) (*mcp.CallToolResult, listAppsOut, error) {
		apps, err := s.core.ListApps()
		if err != nil {
			return apiErrResult[listAppsOut](err)
		}
		return nil, listAppsOut{Apps: admincore.RedactApps(apps)}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_upsert_app",
		Description: "Add or update a custom app (reverse proxy to a local service). Live mutation — no restart. Pass either URL or the scheme/host/port/socket quartet.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in upsertAppIn) (*mcp.CallToolResult, upsertAppOut, error) {
		params := admincore.AppUpsertParams{
			AppConfig: conf.AppConfig{
				Name:               in.Name,
				Icon:               in.Icon,
				Scheme:             in.Scheme,
				Host:               in.Host,
				Port:               in.Port,
				Socket:             in.Socket,
				Allow:              in.Allow,
				Enabled:            in.Enabled,
				RequireLogin:       in.RequireLogin,
				ElevationRequired:  in.ElevationRequired,
				LANOnlyPaths:       in.LANOnlyPaths,
				IndexPath:          in.IndexPath,
				TrustCloudIdentity: in.TrustCloudIdentity,
				ProfileVariants:    in.ProfileVariants,
				ExposeTokenSHA256:  in.ExposeTokenSHA256,
				ExposeExpires:      in.ExposeExpires,
				MCPPort:            in.MCPPort,
			},
			URL: in.URL,
		}
		ac, err := s.core.UpsertApp(params)
		if err != nil {
			return apiErrResult[upsertAppOut](err)
		}
		return nil, upsertAppOut{OK: true, App: admincore.RedactApp(ac)}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_delete_app",
		Description: "Remove a custom app by name. Idempotent — no error when the app doesn't exist.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in byNameIn) (*mcp.CallToolResult, okOut, error) {
		if err := s.core.DeleteApp(in.Name); err != nil {
			return apiErrResult[okOut](err)
		}
		return nil, okOut{OK: true}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_set_app_enabled",
		Description: "Flip an app's Enabled flag without re-supplying its target (the CLI verbs `outpost apps stop` / `outpost apps start` delegate here). Only flips the proxy gate — the upstream container/process is untouched. 404s when the app name isn't registered.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in setAppEnabledIn) (*mcp.CallToolResult, upsertAppOut, error) {
		ac, err := s.core.SetAppEnabled(in.Name, in.Enabled)
		if err != nil {
			return apiErrResult[upsertAppOut](err)
		}
		return nil, upsertAppOut{OK: true, App: admincore.RedactApp(ac)}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_rotate_app_token",
		Description: "Rotate the per-app provisioning bearer. Only valid when the app has trust_cloud_identity enabled. Returns the new token; the operator must update the cooperating app's config before its next push.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in byNameIn) (*mcp.CallToolResult, rotateTokenOut, error) {
		tok, err := s.core.RotateProvisioningToken(in.Name)
		if err != nil {
			return apiErrResult[rotateTokenOut](err)
		}
		return nil, rotateTokenOut{OK: true, ProvisioningToken: tok}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_get_app_sso_secret",
		Description: "Return the per-app HMAC secret outpost signs identity headers with (X-Outpost-Identity-Sig). Operator pastes the value into the cooperating app's config so the app can verify the signature. Only valid when trust_cloud_identity is on.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in byNameIn) (*mcp.CallToolResult, ssoSecretOut, error) {
		sec, err := s.core.GetSSOSecret(in.Name)
		if err != nil {
			return apiErrResult[ssoSecretOut](err)
		}
		return nil, ssoSecretOut{OK: true, SSOSecret: sec}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_rotate_app_sso_secret",
		Description: "Rotate the per-app HMAC secret. Only valid when trust_cloud_identity is on. Returns the new secret; the operator must update the cooperating app's config before the next request or identity verification will fail.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in byNameIn) (*mcp.CallToolResult, ssoSecretOut, error) {
		sec, err := s.core.RotateSSOSecret(in.Name)
		if err != nil {
			return apiErrResult[ssoSecretOut](err)
		}
		return nil, ssoSecretOut{OK: true, SSOSecret: sec}, nil
	})

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "outpost_suggest_apps",
		Description: "Probe well-known sockets (podman, docker, ollama) and the ycode manifest. Returns candidate apps the operator could register with outpost_upsert_app. Read-only — no mutation.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyIn) (*mcp.CallToolResult, suggestionsOut, error) {
		out, err := s.core.AppSuggestions()
		if err != nil {
			return apiErrResult[suggestionsOut](err)
		}
		return nil, suggestionsOut{Suggestions: out}, nil
	})
}
