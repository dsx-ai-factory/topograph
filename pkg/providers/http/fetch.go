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
	"maps"
	nethttp "net/http"
	"strconv"

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/internal/httpreq"
)

// fetchAll collects every page before returning. Any failure discards all
// pages, so a partial inventory never reaches graph conversion.
func (p *Provider) fetchAll(ctx context.Context, auth authenticator, pageSize int) ([]*record, *httperr.Error) {
	pc := p.cfg.pagination
	var records []*record
	pageNum, offset, cursor := *pc.InitialPage, *pc.InitialOffset, ""
	// usedCursors catches cycles such as A, B, A, not only an immediate repeat.
	// It holds at most maxPages entries.
	usedCursors := map[string]bool{}

	for pageIndex := 0; ; pageIndex++ {
		if pageIndex >= p.cfg.maxPages {
			return nil, badGateway("pagination exceeded %d pages without reaching the last page", p.cfg.maxPages)
		}

		query := maps.Clone(p.cfg.query)
		if pc.SizeParam != "" {
			query.Set(pc.SizeParam, strconv.Itoa(pageSize))
		}
		switch pc.Mode {
		case paginationPage:
			query.Set(pc.PageParam, strconv.Itoa(pageNum))
		case paginationOffset:
			query.Set(pc.OffsetParam, strconv.Itoa(offset))
		case paginationCursor:
			if cursor != "" {
				query.Set(pc.CursorParam, cursor)
			}
		}

		body, err := p.get(ctx, auth, query.Encode())
		if err != nil {
			return nil, err
		}
		pg, err := p.cfg.parser.parse(body, pageIndex)
		if err != nil {
			return nil, err
		}
		records = append(records, pg.records...)
		klog.V(4).Infof("http provider: page %d returned %d items", pageIndex, len(pg.records))

		switch pc.Mode {
		case paginationNone:
			return records, nil
		case paginationPage, paginationOffset:
			if len(pg.records) == 0 || (pc.Completion == completionShort && len(pg.records) < pageSize) {
				return records, nil
			}
			pageNum++
			offset += len(pg.records)
		case paginationCursor:
			if pg.nextCursor == "" {
				return records, nil
			}
			if usedCursors[pg.nextCursor] {
				return nil, badGateway("page %d: upstream returned a cursor it already returned", pageIndex)
			}
			usedCursors[pg.nextCursor] = true
			cursor = pg.nextCursor
		}
	}
}

// get performs one topology GET with bounded retries under the shared HTTP
// retry policy. The authentication header is resolved before every attempt, so
// a renewed token is used after a long retry wait. A failure to obtain the
// header or build the request is returned at once with its own status, never
// retried here. Errors never contain URLs, query values, or bodies.
func (p *Provider) get(ctx context.Context, auth authenticator, rawQuery string) ([]byte, *httperr.Error) {
	u := *p.cfg.url
	u.RawQuery = rawQuery
	target := u.String()

	// buildErr is an authentication or request-construction failure, reported
	// with its own status. The request function returns a 400 instead, which
	// the shared retry policy never retries, so the failure ends the loop.
	var buildErr *httperr.Error
	stop := func(err *httperr.Error) (*nethttp.Request, *httperr.Error) {
		buildErr = err
		return nil, httperr.NewError(nethttp.StatusBadRequest, "request not sent")
	}
	opts := httpreq.RequestOptions{
		Client:           p.client,
		MaxResponseBytes: p.cfg.maxResponseBytes,
		Redact:           true,
		Backoff:          p.backoff,
	}
	body, err := httpreq.DoRequestWithRetriesAndOptions(func() (*nethttp.Request, *httperr.Error) {
		value, aerr := auth.header(ctx)
		if aerr != nil {
			return stop(aerr)
		}
		req, reqErr := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, target, nil)
		if reqErr != nil {
			return stop(httperr.NewError(nethttp.StatusInternalServerError, "invalid topology request"))
		}
		req.Header = p.cfg.headers.Clone()
		if p.cfg.authHeader != "" {
			req.Header.Set(p.cfg.authHeader, value)
		}
		return req, nil
	}, false, opts)
	if err == nil {
		return body, nil
	}
	if buildErr != nil {
		return nil, buildErr
	}

	// The shared helper has already redacted the error; keep its status.
	// Redirects are not followed, so the topology host keeps the credentials.
	// Report one as an upstream failure, not as topograph's own redirect.
	code := err.Code()
	if code < 400 || code > 599 {
		code = nethttp.StatusBadGateway
	}
	return nil, httperr.NewError(code, "topology endpoint: "+err.Error())
}
