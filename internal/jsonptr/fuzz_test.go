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

package jsonptr

import (
	"encoding/json"
	"testing"
)

// FuzzParse checks that a parsed pointer renders back to its input and that
// Lookup never panics on any JSON document.
func FuzzParse(f *testing.F) {
	doc := []byte(`{"a":{"b":[1,{"c~/d":2}]},"":3}`)
	for _, s := range []string{"", "/", "/a/b", "/a/b/1/c~0~1d", "/a/b/01", "/a/b/-1", "a", "/~2", "/~"} {
		f.Add(s, doc)
	}
	f.Fuzz(func(t *testing.T, value string, doc []byte) {
		p, ok := Parse(value)
		if !ok {
			return
		}
		if len(p) > 0 && p.String() != value {
			t.Fatalf("Parse(%q).String() = %q", value, p.String())
		}
		var v any
		if json.Unmarshal(doc, &v) == nil {
			_, _ = p.Lookup(v)
		}
	})
}
