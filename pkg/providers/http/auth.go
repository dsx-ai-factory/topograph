// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package http

import (
	"context"
	nethttp "net/http"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/httpauth"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
)

const (
	authNone   = "none"
	authOAuth2 = "oauth2"
	authBearer = "bearer"
	authBasic  = "basic"
	authAPIKey = "apiKey"
)

// AuthParams is the provider.params.auth block. The oauth2 and bearer blocks
// reuse the shared httpauth configuration types.
type AuthParams struct {
	Type       string                      `mapstructure:"type"`
	OAuth2     *httpauth.OAuth2Config      `mapstructure:"oauth2"`
	Bearer     *httpauth.BearerLoginConfig `mapstructure:"bearer"`
	HeaderName string                      `mapstructure:"headerName"`
}

// authenticator supplies the authentication header for one outgoing request.
// A new authenticator is created for every discovery invocation, so tokens are
// reused across pages and retries but never across invocations.
type authenticator interface {
	header(ctx context.Context) (name, value string, err *httperr.Error)
}

// parseAuth validates provider.params.auth and credentials without network
// I/O. It returns the header name the authenticator sets, which static
// request headers must not set, and a constructor for per-invocation
// authenticators. An absent or empty block selects none.
func parseAuth(params *AuthParams, creds httpauth.Credentials, client *nethttp.Client) (string, func() authenticator, *httperr.Error) {
	if params == nil || *params == (AuthParams{}) {
		params = &AuthParams{Type: authNone}
	}
	if params.Type == "" {
		return "", nil, badRequest("'auth.type' is required when 'auth' is set")
	}
	// Reject flow blocks that do not belong to the selected type.
	if params.OAuth2 != nil && params.Type != authOAuth2 {
		return "", nil, badRequest("'auth.oauth2' requires 'auth.type: oauth2'")
	}
	if params.Bearer != nil && params.Type != authBearer {
		return "", nil, badRequest("'auth.bearer' requires 'auth.type: bearer'")
	}
	if params.HeaderName != "" && params.Type != authAPIKey {
		return "", nil, badRequest("'auth.headerName' requires 'auth.type: apiKey'")
	}

	static := func(name, value string) (string, func() authenticator, *httperr.Error) {
		return name, func() authenticator { return &staticAuth{name: name, value: value} }, nil
	}

	switch params.Type {
	case authNone:
		return static("", "")
	case authBasic:
		if err := requireCreds(creds, "basic", "username", "password"); err != nil {
			return "", nil, err
		}
		return static("Authorization", httpauth.BasicHeader(creds["username"], creds["password"]))
	case authAPIKey:
		if !validHeaderName(params.HeaderName) {
			return "", nil, badRequest("'auth.headerName' must be a valid HTTP header name")
		}
		if err := requireCreds(creds, "apiKey", "apiKey"); err != nil {
			return "", nil, err
		}
		if !validHeaderValue(creds["apiKey"]) {
			return "", nil, badRequest("the \"apiKey\" credential contains invalid characters")
		}
		return static(params.HeaderName, creds["apiKey"])
	case authOAuth2:
		cfg := httpauth.AuthConfig{Type: authOAuth2, OAuth2: params.OAuth2}
		if err := httpauth.Validate(cfg, creds); err != nil {
			return "", nil, err
		}
		return "Authorization", func() authenticator { return &oauth2Auth{cfg: cfg, creds: creds, client: client} }, nil
	case authBearer:
		cfg := httpauth.AuthConfig{Type: authBearer, Bearer: params.Bearer}
		if err := httpauth.Validate(cfg, creds); err != nil {
			return "", nil, err
		}
		return "Authorization", func() authenticator { return &bearerAuth{cfg: cfg, creds: creds, client: client} }, nil
	default:
		return "", nil, badRequest("unsupported 'auth.type' %q", params.Type)
	}
}

// credentialsFromConfig converts providers.Config.Creds, rejecting non-string values.
func credentialsFromConfig(raw map[string]any) (httpauth.Credentials, *httperr.Error) {
	creds := make(httpauth.Credentials, len(raw))
	for key, value := range raw {
		s, ok := value.(string)
		if !ok {
			// Name the key only; never format a credential value.
			return nil, badRequest("credential %q must be a string", key)
		}
		creds[key] = s
	}
	return creds, nil
}

func requireCreds(creds httpauth.Credentials, flow string, keys ...string) *httperr.Error {
	for _, key := range keys {
		if strings.TrimSpace(creds[key]) == "" {
			return badRequest("%s authentication requires a nonempty %q credential", flow, key)
		}
	}
	return nil
}

// staticAuth sets a fixed header value.
type staticAuth struct{ name, value string }

func (a *staticAuth) header(context.Context) (string, string, *httperr.Error) {
	return a.name, a.value, nil
}

// oauth2Auth creates its token source on first use. The source renews the
// token before expiry, so long paginated runs keep working.
type oauth2Auth struct {
	cfg    httpauth.AuthConfig
	creds  httpauth.Credentials
	client *nethttp.Client

	source *httpauth.TokenSource
}

func (a *oauth2Auth) header(ctx context.Context) (string, string, *httperr.Error) {
	if a.source == nil {
		source, err := httpauth.NewClientCredentialsSource(a.cfg, a.creds, a.client)
		if err != nil {
			return "", "", err
		}
		a.source = source
	}
	token, err := a.source.Token(ctx)
	if err != nil {
		return "", "", err
	}
	return "Authorization", httpauth.BearerHeader(token.AccessToken), nil
}

// bearerAuth acquires a custom login token once per invocation and reuses it
// for every page and retry. Expiry is not inferred.
type bearerAuth struct {
	cfg    httpauth.AuthConfig
	creds  httpauth.Credentials
	client *nethttp.Client

	token string
}

func (a *bearerAuth) header(ctx context.Context) (string, string, *httperr.Error) {
	if a.token == "" {
		token, err := httpauth.AcquireToken(ctx, a.cfg, a.creds, a.client)
		if err != nil {
			return "", "", err
		}
		a.token = token
	}
	return "Authorization", httpauth.BearerHeader(a.token), nil
}
