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

package topology

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzGetTopologyRequest parses arbitrary request bodies. A parsed request
// must render with String() without a raw line break in any client value, so
// the verbose request dump cannot forge log lines, and must hash without
// panicking.
func FuzzGetTopologyRequest(f *testing.F) {
	files, err := filepath.Glob("../../tests/payloads/*.json")
	if err != nil {
		f.Fatal(err)
	}
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(body)
	}
	f.Add([]byte(`{"provider":{"name":"p\ny","creds":{"k":"v"}},"engine":{"name":"e\r","params":{"x":["a\nb"]}},"nodes":[{"region":"r\n","instances":{"i\n":"n\n"}}]}`))

	f.Fuzz(func(t *testing.T, body []byte) {
		tr, err := GetTopologyRequest(body)
		if err != nil {
			return
		}
		dump := strings.TrimSuffix(tr.String(), "\n")
		for i, line := range strings.Split(dump, "\n") {
			// String() puts each field on its own line indented by two
			// spaces; any other line came from a client value.
			if i > 0 && !strings.HasPrefix(line, "  ") {
				t.Fatalf("String() has an unescaped line break: %q", dump)
			}
		}
		_, _ = tr.Hash()
	})
}
