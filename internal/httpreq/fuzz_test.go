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

package httpreq

import (
	"net/http"
	"testing"
)

// FuzzParseRetryAfter checks that an upstream Retry-After header never yields
// a negative delay or one above maxRetryAfter.
func FuzzParseRetryAfter(f *testing.F) {
	for _, s := range []string{
		"0",
		"120",
		"-1",
		"99999999999999999999",
		"Wed, 21 Oct 2099 07:28:00 GMT",
		"Wed, 21 Oct 2015 07:28:00 GMT",
		"Wednesday, 21-Oct-99 07:28:00 GMT",
		"garbage",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, value string) {
		resp := &http.Response{Header: http.Header{"Retry-After": []string{value}}}
		delay, ok := ParseRetryAfter(resp)
		if delay < 0 || delay > maxRetryAfter || (!ok && delay != 0) {
			t.Fatalf("ParseRetryAfter(%q) = %v, %v", value, delay, ok)
		}
	})
}
