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
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/internal/jsonptr"
)

// record is a provider-local normalized API record. Only Identity is
// validated for every record; the other fields are validated after matching.
type record struct {
	identity          string
	region            string
	networkPath       []string
	acceleratorDomain string
	// index locates the record in the response for diagnostics.
	page, item int
	// err holds a deferred validation error for non-identity fields, reported
	// only when the record matches a requested instance.
	err string
}

// page is one parsed response page.
type page struct {
	records    []*record
	nextCursor string
}

// parser extracts records with JSON Pointers. The default parser is a parser
// with fixed pointers that match the documented default response. Optional
// pointers are nil when unset; nextCursor is set only with cursor pagination.
type parser struct {
	items             jsonptr.Pointer
	identity          jsonptr.Pointer
	region            jsonptr.Pointer
	networkPath       jsonptr.Pointer
	acceleratorDomain jsonptr.Pointer
	nextCursor        jsonptr.Pointer
}

func newParser(cfg *ParsingConfig, cursor bool) (*parser, *httperr.Error) {
	switch cfg.Type {
	case "", parsingDefault:
		if cfg.ItemsPointer != nil || cfg.Fields != nil {
			return nil, badRequest("'parsing.itemsPointer' and 'parsing.fields' require 'parsing.type: mapping'")
		}
		p := &parser{
			items:             jsonptr.Pointer{"items"},
			identity:          jsonptr.Pointer{"instance_id"},
			region:            jsonptr.Pointer{"region"},
			networkPath:       jsonptr.Pointer{"network_path"},
			acceleratorDomain: jsonptr.Pointer{"accelerator_domain"},
		}
		if cursor {
			p.nextCursor = jsonptr.Pointer{"next_cursor"}
		}
		return p, nil

	case parsingMapping:
		if cfg.ItemsPointer == nil {
			return nil, badRequest("'parsing.itemsPointer' is required with 'parsing.type: mapping' (use \"\" for a top-level array)")
		}
		if cfg.Fields == nil {
			return nil, badRequest("'parsing.fields' is required with 'parsing.type: mapping'")
		}
		f := cfg.Fields
		p := &parser{}
		var err *httperr.Error
		if p.items, err = parsePointer("itemsPointer", *cfg.ItemsPointer, true); err != nil {
			return nil, err
		}
		if f.Identity == "" {
			return nil, badRequest("'parsing.fields.identity' is required")
		}
		if f.NetworkPath == "" && f.AcceleratorDomain == "" {
			return nil, badRequest("'parsing.fields' requires 'networkPath', 'acceleratorDomain', or both")
		}
		for _, field := range []struct {
			name  string
			value string
			dst   *jsonptr.Pointer
		}{
			{"fields.identity", f.Identity, &p.identity},
			{"fields.region", f.Region, &p.region},
			{"fields.networkPath", f.NetworkPath, &p.networkPath},
			{"fields.acceleratorDomain", f.AcceleratorDomain, &p.acceleratorDomain},
		} {
			if field.value == "" {
				continue
			}
			if *field.dst, err = parsePointer(field.name, field.value, false); err != nil {
				return nil, err
			}
		}
		switch {
		case cursor && f.NextCursor == "":
			return nil, badRequest("'parsing.fields.nextCursor' is required with 'pagination.mode: cursor'")
		case !cursor && f.NextCursor != "":
			return nil, badRequest("'parsing.fields.nextCursor' is only valid with 'pagination.mode: cursor'")
		case cursor:
			if p.nextCursor, err = parsePointer("fields.nextCursor", f.NextCursor, false); err != nil {
				return nil, err
			}
		}
		return p, nil

	default:
		return nil, badRequest("'parsing.type' must be %q or %q", parsingDefault, parsingMapping)
	}
}

// parsePointer parses a configured JSON Pointer. The empty pointer selects the
// whole document and is accepted only when allowRoot is set.
func parsePointer(name, value string, allowRoot bool) (jsonptr.Pointer, *httperr.Error) {
	if value == "" && !allowRoot {
		return nil, badRequest("'parsing.%s' must be a nonempty JSON Pointer", name)
	}
	p, ok := jsonptr.Parse(value)
	if !ok {
		return nil, badRequest("'parsing.%s' must be a valid JSON Pointer starting with '/'", name)
	}
	return p, nil
}

// parse decodes one response page. Structural errors and invalid identities
// fail the whole page; other per-record errors are deferred until matching.
func (p *parser) parse(body []byte, pageIndex int) (*page, *httperr.Error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, badGateway("page %d: response is not valid JSON", pageIndex)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, badGateway("page %d: response has trailing data after the JSON document", pageIndex)
	}

	raw, ok := p.items.Lookup(doc)
	if !ok {
		return nil, badGateway("page %d: items array %s is missing", pageIndex, p.items)
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, badGateway("page %d: items %s is not an array", pageIndex, p.items)
	}

	result := &page{records: make([]*record, 0, len(items))}
	for i, item := range items {
		rec, err := p.parseItem(item, pageIndex, i)
		if err != nil {
			return nil, err
		}
		result.records = append(result.records, rec)
	}

	if p.nextCursor != nil {
		if v, ok := optional(p.nextCursor, doc); ok {
			s, ok := v.(string)
			if !ok {
				return nil, badGateway("page %d: next cursor %s is not a string", pageIndex, p.nextCursor)
			}
			result.nextCursor = s
		}
	}
	return result, nil
}

func (p *parser) parseItem(item any, pageIndex, itemIndex int) (*record, *httperr.Error) {
	if _, ok := item.(map[string]any); !ok {
		return nil, badGateway("page %d item %d: item is not a JSON object", pageIndex, itemIndex)
	}
	v, _ := p.identity.Lookup(item)
	id, ok := nonEmptyString(v)
	if !ok {
		return nil, badGateway("page %d item %d: identity %s must be a nonempty string", pageIndex, itemIndex, p.identity)
	}
	rec := &record{identity: id, page: pageIndex, item: itemIndex}
	if msg := p.fill(rec, item); msg != "" {
		rec.err = fmt.Sprintf("page %d item %d (instance %q): %s", pageIndex, itemIndex, id, msg)
	}
	return rec, nil
}

// fill sets the optional record fields and returns a message for the first
// invalid one. Absent and null values are left unset.
func (p *parser) fill(rec *record, item any) string {
	if v, ok := optional(p.region, item); ok {
		if rec.region, ok = nonEmptyString(v); !ok {
			return fmt.Sprintf("region %s must be a nonempty string", p.region)
		}
	}
	if v, ok := optional(p.networkPath, item); ok {
		arr, isArray := v.([]any)
		if !isArray {
			return fmt.Sprintf("network path %s must be an array of strings", p.networkPath)
		}
		rec.networkPath = make([]string, 0, len(arr))
		for j, elem := range arr {
			s, ok := nonEmptyString(elem)
			if !ok {
				return fmt.Sprintf("network path %s element %d must be a nonempty string", p.networkPath, j)
			}
			rec.networkPath = append(rec.networkPath, s)
		}
	}
	if v, ok := optional(p.acceleratorDomain, item); ok {
		if rec.acceleratorDomain, ok = nonEmptyString(v); !ok {
			return fmt.Sprintf("accelerator domain %s must be a nonempty string", p.acceleratorDomain)
		}
	}
	return ""
}

// optional resolves ptr against doc. ok is false when ptr is unset or the
// value is absent or null.
func optional(ptr jsonptr.Pointer, doc any) (value any, ok bool) {
	if ptr == nil {
		return nil, false
	}
	value, found := ptr.Lookup(doc)
	return value, found && value != nil
}

func nonEmptyString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && strings.TrimSpace(s) != ""
}
