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
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseAndLookup(t *testing.T) {
	doc := map[string]any{
		"a/b": map[string]any{"c~d": []any{"x", "y"}},
		"":    "empty-key",
		"nil": nil,
		"~1":  "tilde-one",
		"/":   "slash",
	}
	for _, tc := range []struct {
		ptr   string
		want  any
		found bool
	}{
		{"/a~1b/c~0d/1", "y", true},
		{"/", "empty-key", true},
		{"/a~1b/c~0d/01", nil, false},
		{"/a~1b/c~0d/2", nil, false},
		{"/missing", nil, false},
		{"/a~1b/c~0d/1/deeper", nil, false},
		// A present null is found, unlike a missing key.
		{"/nil", nil, true},
		// ~01 unescapes to "~1", not "/": ~1 is decoded before ~0.
		{"/~01", "tilde-one", true},
		{"/~1", "slash", true},
	} {
		p, ok := Parse(tc.ptr)
		require.True(t, ok, tc.ptr)
		got, found := p.Lookup(doc)
		require.Equal(t, tc.found, found, tc.ptr)
		require.Equal(t, tc.want, got, tc.ptr)
	}

	root, ok := Parse("")
	require.True(t, ok)
	require.Empty(t, root)
	require.Equal(t, `""`, root.String())
	got, found := root.Lookup(doc)
	require.True(t, found)
	require.Equal(t, doc, got)
}

func TestParseRejectsMalformed(t *testing.T) {
	for _, bad := range []string{"a", "/a~", "/a~2", "no-slash"} {
		_, ok := Parse(bad)
		require.False(t, ok, bad)
	}
}

func TestStringRoundTrip(t *testing.T) {
	p, ok := Parse("/a~1b/c~0d")
	require.True(t, ok)
	require.Equal(t, "/a~1b/c~0d", p.String())
}
