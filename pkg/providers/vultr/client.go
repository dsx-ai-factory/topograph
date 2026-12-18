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

package vultr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/httpauth"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/internal/httpreq"
)

const maxPages = 1000

// node and its children mirror the proposed API, not scheduler output.
type node struct {
	ID      string         `json:"node_id"`
	Fabric  *fabric        `json:"fabric"`
	ScaleUp *scaleUpDomain `json:"scale_up_domain"`
}
type fabric struct {
	Tiers []tier `json:"tiers"`
}
type tier struct {
	Tier      int      `json:"tier"`
	SwitchIDs []string `json:"switch_ids"`
}
type scaleUpDomain struct {
	Supported *bool   `json:"supported"`
	Type      *string `json:"type"`
	DomainID  *string `json:"domain_id"`
}
type inventoryPage struct {
	Nodes []node `json:"nodes"`
	Meta  struct {
		Links struct {
			Next *string `json:"next"`
		} `json:"links"`
	} `json:"meta"`
}

func (p *Provider) fetchAll(ctx context.Context, size int) ([]node, *httperr.Error) {
	var inventory []node
	cursor := ""
	seen := map[string]bool{}
	for page := 0; page < maxPages; page++ {
		target := *p.endpoint
		query := url.Values{"per_page": {strconv.Itoa(size)}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		target.RawQuery = query.Encode()
		body, err := httpreq.DoRequestWithRetriesAndOptions(func() (*http.Request, *httperr.Error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
			if err != nil {
				return nil, httperr.NewError(http.StatusBadRequest, "invalid Vultr topology request")
			}
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Authorization", httpauth.BearerHeader(p.apiKey))
			return req, nil
		}, false, httpreq.RequestOptions{
			Client: p.client, MaxResponseBytes: 32 << 20, Redact: true, Backoff: p.backoff,
		})
		if err != nil {
			code := err.Code()
			if code < 400 || code > 599 {
				code = http.StatusBadGateway
			}
			return nil, httperr.NewError(code, fmt.Sprintf("Vultr topology request failed: %s", err.Error()))
		}
		var response inventoryPage
		if err := json.Unmarshal(body, &response); err != nil || response.Nodes == nil {
			return nil, httperr.NewError(http.StatusBadGateway, "Vultr response must contain a nodes array with valid topology records")
		}
		inventory = append(inventory, response.Nodes...)
		if response.Meta.Links.Next == nil || *response.Meta.Links.Next == "" {
			return inventory, nil
		}
		cursor, err = p.nextCursor(*response.Meta.Links.Next)
		if err != nil {
			return nil, err
		}
		if seen[cursor] {
			return nil, httperr.NewError(http.StatusBadGateway, "Vultr pagination cursor repeated")
		}
		seen[cursor] = true
	}
	return nil, httperr.NewError(http.StatusBadGateway, fmt.Sprintf("Vultr pagination exceeded %d pages", maxPages))
}

// nextCursor accepts an opaque cursor or a same-endpoint pagination link. Only
// the extracted cursor is used: upstream links never select a request host.
func (p *Provider) nextCursor(next string) (string, *httperr.Error) {
	if !strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "?") && !strings.Contains(next, "://") {
		return next, nil
	}
	ref, err := url.Parse(next)
	if err != nil {
		return "", httperr.NewError(http.StatusBadGateway, "invalid Vultr pagination link")
	}
	link := p.endpoint.ResolveReference(ref)
	query, err := url.ParseQuery(link.RawQuery)
	if err != nil || link.Scheme != p.endpoint.Scheme || link.Host != p.endpoint.Host || link.Path != p.endpoint.Path || link.User != nil || link.Fragment != "" || len(query["cursor"]) != 1 || query.Get("cursor") == "" {
		return "", httperr.NewError(http.StatusBadGateway, "Vultr pagination link must identify this topology endpoint and one cursor")
	}
	return query.Get("cursor"), nil
}
