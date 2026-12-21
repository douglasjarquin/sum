package auth

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
)

// mcpMetadataLimit bounds every discovery and registration response body.
const mcpMetadataLimit = 64 * 1024

// mcpAuthorizationServer is what discovery proved about a hosted MCP server's
// authorization: the protected resource tokens are bound to, the issuer that
// protects it, and that issuer's endpoints.
type mcpAuthorizationServer struct {
	Resource                string
	Issuer                  string
	AuthorizationEndpoint   string
	TokenEndpoint           string
	RegistrationEndpoint    string
	Scopes                  []string
	IssuerParameterRequired bool
}

func mcpDiscoveryError(format string, args ...any) error {
	return fmt.Errorf("hosted MCP authorization discovery failed: "+format, args...)
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// allowedMCPAuthorizationURL requires HTTPS. Plain HTTP is accepted only for
// a loopback host, and only when the MCP server itself is a loopback HTTP
// endpoint, so a public server can never steer tokens or codes to cleartext.
func allowedMCPAuthorizationURL(name, raw string, loopbackHTTP bool) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, mcpDiscoveryError("%s is not an absolute URL", name)
	}
	switch parsed.Scheme {
	case "https":
		return parsed, nil
	case "http":
		if loopbackHTTP && isLoopbackHost(parsed.Hostname()) {
			return parsed, nil
		}
	}
	return nil, mcpDiscoveryError("%s must use HTTPS", name)
}

// canonicalResource compares resource identifiers by scheme, host, effective
// port, path, and query; scheme and host case and an explicit default port do
// not distinguish two identifiers.
func canonicalResource(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := scheme + "://" + host + path
	if parsed.RawQuery != "" {
		canonical += "?" + parsed.RawQuery
	}
	return canonical, true
}

// bearerChallengeParams returns the auth-params of the first Bearer challenge
// in the WWW-Authenticate headers (RFC 9110 section 11.6.1).
func bearerChallengeParams(headers []string) (map[string]string, bool) {
	for _, header := range headers {
		rest := strings.TrimSpace(header)
		for rest != "" {
			scheme, after, _ := strings.Cut(rest, " ")
			params, remainder := parseAuthParams(after)
			if strings.EqualFold(strings.TrimSpace(scheme), "Bearer") {
				return params, true
			}
			rest = strings.TrimSpace(remainder)
		}
	}
	return nil, false
}

// parseAuthParams reads comma-separated name=value pairs, where a value is a
// token or a quoted string, until it reaches the next challenge's scheme.
func parseAuthParams(text string) (map[string]string, string) {
	params := map[string]string{}
	rest := strings.TrimSpace(text)
	for rest != "" {
		rest = strings.TrimLeft(rest, " ,")
		equals := strings.IndexByte(rest, '=')
		space := strings.IndexAny(rest, " ,")
		if equals <= 0 || (space >= 0 && space < equals) {
			// A bare token is the next challenge's auth-scheme.
			return params, rest
		}
		name := strings.ToLower(strings.TrimSpace(rest[:equals]))
		rest = strings.TrimLeft(rest[equals+1:], " ")
		var value strings.Builder
		if strings.HasPrefix(rest, `"`) {
			index := 1
			for ; index < len(rest); index++ {
				if rest[index] == '\\' && index+1 < len(rest) {
					index++
					value.WriteByte(rest[index])
					continue
				}
				if rest[index] == '"' {
					break
				}
				value.WriteByte(rest[index])
			}
			if index >= len(rest) {
				return params, ""
			}
			rest = rest[index+1:]
		} else {
			end := strings.IndexAny(rest, " ,")
			if end < 0 {
				end = len(rest)
			}
			value.WriteString(rest[:end])
			rest = rest[end:]
		}
		if _, seen := params[name]; !seen {
			params[name] = value.String()
		}
		rest = strings.TrimLeft(rest, " ")
		if !strings.HasPrefix(rest, ",") {
			return params, rest
		}
	}
	return params, ""
}

// probeMCPChallenge sends one unauthenticated initialize request and returns
// the Bearer challenge the server answers with. No credential is attached.
func (m *Manager) probeMCPChallenge(ctx context.Context, serverURL string) (map[string]string, error) {
	body := []byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"sum","version":"1"}}}`)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, bytes.NewReader(body))
	if err != nil {
		return nil, mcpDiscoveryError("MCP server URL is invalid")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := m.client.Do(request)
	if err != nil {
		return nil, mcpDiscoveryError("MCP server could not be reached")
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, mcpMetadataLimit))
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return nil, mcpDiscoveryError("MCP server answered without requiring authorization; Sum connects to hosted MCP servers only through OAuth")
	}
	if response.StatusCode != http.StatusUnauthorized {
		return nil, mcpDiscoveryError("MCP server answered the unauthenticated request with status %d instead of an authorization challenge", response.StatusCode)
	}
	params, ok := bearerChallengeParams(response.Header.Values("WWW-Authenticate"))
	if !ok {
		return nil, mcpDiscoveryError("MCP server's 401 carried no Bearer challenge")
	}
	if params["resource_metadata"] == "" {
		return nil, mcpDiscoveryError("MCP server's Bearer challenge named no resource_metadata")
	}
	return params, nil
}

// fetchMCPMetadata GETs one metadata document, follows no redirect, reads at
// most mcpMetadataLimit bytes, and decodes it into out.
func (m *Manager) fetchMCPMetadata(ctx context.Context, name string, target *url.URL, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return mcpDiscoveryError("%s URL is invalid", name)
	}
	request.Header.Set("Accept", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return mcpDiscoveryError("%s could not be fetched", name)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return mcpDiscoveryError("%s answered with status %d", name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, mcpMetadataLimit+1))
	if err != nil {
		return mcpDiscoveryError("%s could not be read", name)
	}
	if len(body) > mcpMetadataLimit {
		return mcpDiscoveryError("%s exceeded %d bytes", name, mcpMetadataLimit)
	}
	if err = json.Unmarshal(body, out); err != nil {
		return mcpDiscoveryError("%s is not a valid metadata document", name)
	}
	return nil
}

// authorizationServerMetadataURL inserts the RFC 8414 well-known segment
// between the issuer's host and path.
func authorizationServerMetadataURL(issuer *url.URL) *url.URL {
	metadata := *issuer
	path := strings.TrimSuffix(issuer.EscapedPath(), "/")
	metadata.Path = ""
	metadata.RawPath = ""
	parsed, _ := url.Parse("/.well-known/oauth-authorization-server" + path)
	metadata.Path = parsed.Path
	metadata.RawPath = parsed.RawPath
	return &metadata
}

// discoverMCPAuthorization follows the MCP authorization discovery chain from
// the server URL: the 401 challenge, the protected-resource metadata
// (RFC 9728), and the authorization-server metadata (RFC 8414). Every step
// fails closed with a specific reason.
func (m *Manager) discoverMCPAuthorization(ctx context.Context, serverURL string) (mcpAuthorizationServer, error) {
	var server mcpAuthorizationServer
	wantResource, ok := canonicalResource(serverURL)
	if !ok {
		return server, mcpDiscoveryError("MCP server URL is invalid")
	}
	parsedServer, _ := url.Parse(serverURL)
	loopbackHTTP := parsedServer.Scheme == "http" && isLoopbackHost(parsedServer.Hostname())
	if _, err := allowedMCPAuthorizationURL("MCP server URL", serverURL, loopbackHTTP); err != nil {
		return server, err
	}
	challenge, err := m.probeMCPChallenge(ctx, serverURL)
	if err != nil {
		return server, err
	}
	resourceMetadataURL, err := allowedMCPAuthorizationURL("protected-resource metadata URL", challenge["resource_metadata"], loopbackHTTP)
	if err != nil {
		return server, err
	}
	var resource struct {
		Resource               string   `json:"resource"`
		AuthorizationServers   []string `json:"authorization_servers"`
		ScopesSupported        []string `json:"scopes_supported"`
		BearerMethodsSupported []string `json:"bearer_methods_supported"`
	}
	if err = m.fetchMCPMetadata(ctx, "protected-resource metadata", resourceMetadataURL, &resource); err != nil {
		return server, err
	}
	if gotResource, valid := canonicalResource(resource.Resource); !valid || gotResource != wantResource {
		return server, mcpDiscoveryError("protected-resource metadata describes a different resource than the connection's MCP server URL")
	}
	if resource.BearerMethodsSupported != nil && !slices.Contains(resource.BearerMethodsSupported, "header") {
		return server, mcpDiscoveryError("protected resource does not accept bearer tokens in the Authorization header")
	}
	if len(resource.AuthorizationServers) != 1 {
		return server, mcpDiscoveryError("protected-resource metadata must name exactly one authorization server, found %d", len(resource.AuthorizationServers))
	}
	issuer := resource.AuthorizationServers[0]
	issuerURL, err := allowedMCPAuthorizationURL("authorization server issuer", issuer, loopbackHTTP)
	if err != nil {
		return server, err
	}
	if issuerURL.RawQuery != "" {
		return server, mcpDiscoveryError("authorization server issuer must not carry a query")
	}
	var metadata struct {
		Issuer                                     string   `json:"issuer"`
		AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
		TokenEndpoint                              string   `json:"token_endpoint"`
		RegistrationEndpoint                       string   `json:"registration_endpoint"`
		ResponseTypesSupported                     []string `json:"response_types_supported"`
		GrantTypesSupported                        []string `json:"grant_types_supported"`
		CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
		TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
		AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
	}
	if err = m.fetchMCPMetadata(ctx, "authorization-server metadata", authorizationServerMetadataURL(issuerURL), &metadata); err != nil {
		return server, err
	}
	if metadata.Issuer != issuer {
		return server, mcpDiscoveryError("authorization-server metadata issuer does not match the issuer the protected resource names")
	}
	endpoints := []struct {
		name  string
		value string
	}{
		{"authorization endpoint", metadata.AuthorizationEndpoint},
		{"token endpoint", metadata.TokenEndpoint},
		{"registration endpoint", metadata.RegistrationEndpoint},
	}
	for _, endpoint := range endpoints {
		if endpoint.value == "" {
			if endpoint.name == "registration endpoint" {
				return server, mcpDiscoveryError("authorization server offers no dynamic client registration")
			}
			return server, mcpDiscoveryError("authorization-server metadata has no %s", endpoint.name)
		}
		if _, err = allowedMCPAuthorizationURL(endpoint.name, endpoint.value, loopbackHTTP); err != nil {
			return server, err
		}
	}
	if !slices.Contains(metadata.CodeChallengeMethodsSupported, "S256") {
		return server, mcpDiscoveryError("authorization server does not advertise PKCE S256")
	}
	if !slices.Contains(metadata.ResponseTypesSupported, "code") {
		return server, mcpDiscoveryError("authorization server does not support the authorization code response type")
	}
	if metadata.GrantTypesSupported != nil && !slices.Contains(metadata.GrantTypesSupported, "authorization_code") {
		return server, mcpDiscoveryError("authorization server does not support the authorization code grant")
	}
	if metadata.TokenEndpointAuthMethodsSupported != nil && !slices.Contains(metadata.TokenEndpointAuthMethodsSupported, "none") {
		return server, mcpDiscoveryError("authorization server does not accept public clients")
	}
	scopes := strings.Fields(challenge["scope"])
	if len(scopes) == 0 {
		scopes = append([]string{}, resource.ScopesSupported...)
	}
	if scopes == nil {
		scopes = []string{}
	}
	return mcpAuthorizationServer{
		Resource:                serverURL,
		Issuer:                  issuer,
		AuthorizationEndpoint:   metadata.AuthorizationEndpoint,
		TokenEndpoint:           metadata.TokenEndpoint,
		RegistrationEndpoint:    metadata.RegistrationEndpoint,
		Scopes:                  scopes,
		IssuerParameterRequired: metadata.AuthorizationResponseIssParameterSupported,
	}, nil
}

// registerMCPClient performs RFC 7591 dynamic client registration as a public
// client (token_endpoint_auth_method "none") for exactly one redirect URI. It
// refuses a response that assigns a client secret or another authentication
// method, because Sum registers only public clients, and one that does not
// list the requested redirect URI among its redirect_uris.
func (m *Manager) registerMCPClient(ctx context.Context, server mcpAuthorizationServer, redirectURI string) (string, error) {
	metadata := map[string]any{
		"client_name":                "Sum",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	if len(server.Scopes) > 0 {
		metadata["scope"] = strings.Join(server.Scopes, " ")
	}
	payload, err := json.Marshal(metadata)
	if err != nil {
		return "", errors.New("client registration request could not be encoded")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.RegistrationEndpoint, bytes.NewReader(payload))
	if err != nil {
		return "", errors.New("client registration endpoint is invalid")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return "", errors.New("client registration request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, mcpMetadataLimit+1))
	if err != nil || len(body) > mcpMetadataLimit {
		return "", errors.New("client registration response could not be read")
	}
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &failure) == nil && failure.Error != "" {
			return "", fmt.Errorf("authorization server refused client registration: %s", redact.String(failure.Error))
		}
		return "", fmt.Errorf("authorization server refused client registration with status %d", response.StatusCode)
	}
	var registered struct {
		ClientID                string   `json:"client_id"`
		ClientSecret            string   `json:"client_secret"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		RedirectURIs            []string `json:"redirect_uris"`
	}
	if err = json.Unmarshal(body, &registered); err != nil || registered.ClientID == "" {
		return "", errors.New("client registration response carried no client_id")
	}
	if registered.ClientSecret != "" || (registered.TokenEndpointAuthMethod != "" && registered.TokenEndpointAuthMethod != "none") {
		return "", errors.New("authorization server registered a confidential client; Sum registers only public clients")
	}
	// RFC 7591 section 3.2.1 returns every registered metadata value, so a
	// response that does not list the requested redirect did not register it.
	if !slices.Contains(registered.RedirectURIs, redirectURI) {
		return "", errors.New("client registration response does not include the requested redirect URI")
	}
	return registered.ClientID, nil
}
