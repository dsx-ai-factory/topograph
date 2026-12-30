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

package cluset

import (
	"slices"
	"strings"
	"testing"
)

// FuzzExpandWithLimit checks that a bounded expansion never panics and never
// returns more names than its limit, whatever the compacted input.
func FuzzExpandWithLimit(f *testing.F) {
	for _, s := range []string{
		"n[1-3]",
		"n[01-10,15]",
		"a,b[1-2],c",
		"x[9223372036854775806-9223372036854775807]",
		"n[5-1]",
		"n[-]",
		"[",
		"n[[1-2]]",
	} {
		f.Add(s)
	}
	const limit = 1000
	f.Fuzz(func(t *testing.T, list string) {
		out, err := expandWithLimit(splitList(list), limit)
		if err == nil && len(out) > limit {
			t.Fatalf("expandWithLimit(%q) returned %d names, limit %d", list, len(out), limit)
		}
	})
}

// FuzzCompactRoundTrip checks that expanding a compacted list of node names
// gives back the same set of names.
func FuzzCompactRoundTrip(f *testing.F) {
	f.Add("n1,n2,n3,n10,gpu,gpu1,a09,a10")
	f.Add("node8,node09,node10")
	f.Fuzz(func(t *testing.T, list string) {
		var names []string
		for name := range strings.SplitSeq(list, ",") {
			// Compact only sees real node names: no range syntax, and short
			// enough that a numeric suffix stays well inside an int.
			if name == "" || strings.ContainsAny(name, "[]-, ") || len(name) > 20 {
				return
			}
			names = append(names, name)
		}
		if len(names) > 50 {
			return
		}

		compacted := Compact(names)
		got, err := expandWithLimit(compacted, 10_000)
		if err != nil {
			t.Fatalf("expanding Compact(%q) = %q: %v", names, compacted, err)
		}

		want := slices.Clone(names)
		slices.Sort(want)
		want = slices.Compact(want)
		slices.Sort(got)
		got = slices.Compact(got)
		if !slices.Equal(got, want) {
			t.Fatalf("Compact(%q) = %q expands to %q", names, compacted, got)
		}
	})
}
