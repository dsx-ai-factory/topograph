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

package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dsx-ai-factory/topograph/pkg/config"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// FuzzLookupHandler drives the /v1/lookup handler with arbitrary request
// bodies: readRequest, validate, Hash and the result lookup. It never reaches
// a provider. The handler must answer with a client status, never a server
// error or a panic.
func FuzzLookupHandler(f *testing.F) {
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
	f.Add([]byte(`{"provider":{"name":"test"},"engine":{"name":"slurm"}}`))
	f.Add([]byte(`{"provider":{"name":"unknown"},"engine":{"name":"slurm"}}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(``))

	oldSrv := srv
	srv = initHttpServer(context.Background(), &config.Config{
		Provider:                topology.Provider{Name: "test"},
		Engine:                  topology.Engine{Name: "slurm"},
		RequestAggregationDelay: time.Hour,
	})
	f.Cleanup(func() {
		srv.Stop(nil)
		srv = oldSrv
	})

	f.Fuzz(func(t *testing.T, body []byte) {
		w := httptest.NewRecorder()
		lookup(w, httptest.NewRequest(http.MethodPost, "/v1/lookup", bytes.NewReader(body)))
		switch w.Code {
		case http.StatusOK, http.StatusAccepted, http.StatusBadRequest, http.StatusNotFound:
		default:
			t.Fatalf("status %d for body %q: %s", w.Code, body, w.Body.String())
		}
	})
}
