// SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package gcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPdshCmd(t *testing.T) {
	expected := fmt.Sprintf(`v=$(curl -fsS -H "Metadata-Flavor: Google" %s) && echo $v`, IMDSInstanceURL)
	require.Equal(t, expected, pdshCmd(IMDSInstanceURL))
}

func TestConvertRegion(t *testing.T) {
	testCases := []struct {
		name string
		in   string
		out  string
	}{
		{
			name: "Case 1: empty string",
		},
		{
			name: "Case 2: single path",
			in:   "region",
			out:  "region",
		},
		{
			name: "Case 3: nested path",
			in:   "projects/project/zones/region",
			out:  "region",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.out, convertRegion(tc.in))
		})
	}
}

func TestPdshCmdOutput(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not found")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/value":
			_, _ = w.Write([]byte("value-1"))
		case "/json":
			_, _ = w.Write([]byte("{\n  \"a\": 1\n}\n"))
		default:
			http.Error(w, "<html>not found</html>", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	testCases := []struct {
		name    string
		path    string
		output  string
		success bool
	}{
		{
			name:    "Case 1: value",
			path:    "/value",
			output:  "value-1\n",
			success: true,
		},
		{
			name:    "Case 2: multi-line body stays on one line",
			path:    "/json",
			output:  "{ \"a\": 1 }\n",
			success: true,
		},
		{
			name:    "Case 3: HTTP error prints nothing",
			path:    "/missing",
			success: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Command("sh", "-c", pdshCmd(srv.URL+tc.path)).Output()
			require.Equal(t, tc.output, string(out))
			require.Equal(t, tc.success, err == nil)
		})
	}
}
