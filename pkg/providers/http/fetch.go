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
		if pageIndex >= pc.MaxPages {
			return nil, badGateway("pagination exceeded 'maxPages' (%d) without reaching the last page", pc.MaxPages)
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
// header is returned at once with its own status, never retried here. Errors
// never contain URLs, query values, or bodies.
func (p *Provider) get(ctx context.Context, auth authenticator, rawQuery string) ([]byte, *httperr.Error) {
	u := *p.cfg.url
	u.RawQuery = rawQuery
	target := u.String()

	var authErr *httperr.Error
	opts := httpreq.RequestOptions{
		Client:           p.client,
		MaxResponseBytes: p.cfg.maxResponseBytes,
		Redact:           true,
		Backoff:          p.backoff,
		StopOnBuildError: true,
	}
	body, err := httpreq.DoRequestWithRetriesAndOptions(func() (*nethttp.Request, *httperr.Error) {
		value, aerr := auth.header(ctx)
		if aerr != nil {
			authErr = aerr
			return nil, aerr
		}
		req, reqErr := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, target, nil)
		if reqErr != nil {
			return nil, httperr.NewError(nethttp.StatusBadRequest, "invalid topology request")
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
	if authErr != nil {
		return nil, authErr
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		code, _ := httpreq.CancellationStatus(ctxErr)
		return nil, httperr.NewError(code, "topology request canceled or timed out")
	}
	switch {
	case httpreq.IsResponseTooLarge(err):
		return nil, badGateway("topology response exceeds 'maxResponseBytes' (%d)", p.cfg.maxResponseBytes)
	case err.Code() >= 300 && err.Code() < 400:
		return nil, badGateway("topology request was redirected (HTTP %d); redirects are not followed", err.Code())
	case err.Code() == nethttp.StatusGatewayTimeout:
		return nil, httperr.NewError(nethttp.StatusGatewayTimeout, "topology request timed out")
	case err.Code() == nethttp.StatusBadGateway:
		// Also the status given to a transport failure, so it names no upstream status.
		return nil, badGateway("topology request failed")
	default:
		return nil, badGateway("topology request failed (HTTP %d)", err.Code())
	}
}
