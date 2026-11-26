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

// Package jsonptr parses and evaluates RFC 6901 JSON Pointers against decoded
// JSON documents (map[string]any, []any and scalars).
package jsonptr

import (
	"strconv"
	"strings"
)

// Pointer is a parsed JSON Pointer: its unescaped reference tokens. The empty
// pointer selects the whole document.
type Pointer []string

// Parse parses an RFC 6901 pointer and validates its '~' escapes. The empty
// string yields the root pointer; callers that need a nonempty pointer must
// check for it. ok is false for malformed input.
func Parse(value string) (p Pointer, ok bool) {
	if value == "" {
		return Pointer{}, true
	}
	if !strings.HasPrefix(value, "/") {
		return nil, false
	}
	parts := strings.Split(value[1:], "/")
	for i, part := range parts {
		for j := 0; j < len(part); j++ {
			if part[j] == '~' {
				if j+1 == len(part) || (part[j+1] != '0' && part[j+1] != '1') {
					return nil, false
				}
				j++
			}
		}
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
	}
	return parts, true
}

// Lookup resolves p against doc. found is false when any step is absent.
func (p Pointer) Lookup(doc any) (value any, found bool) {
	for _, part := range p {
		switch current := doc.(type) {
		case map[string]any:
			next, ok := current[part]
			if !ok {
				return nil, false
			}
			doc = next
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(current) || strconv.Itoa(index) != part {
				return nil, false
			}
			doc = current[index]
		default:
			return nil, false
		}
	}
	return doc, true
}

// String renders the pointer in its escaped form; the root renders as `""`.
func (p Pointer) String() string {
	if len(p) == 0 {
		return `""`
	}
	var b strings.Builder
	for _, part := range p {
		b.WriteByte('/')
		b.WriteString(strings.ReplaceAll(strings.ReplaceAll(part, "~", "~0"), "/", "~1"))
	}
	return b.String()
}
