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

package server

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/pkg/config"
	"github.com/dsx-ai-factory/topograph/pkg/test"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const (
	simpleSlurmPayload = `
{
  "provider": {
    "name": "%s"
  },
  "engine": {
    "name": "slurm"
  }
}
`
	simpleSlurmConfig = `SwitchName=S1 Switches=S[2-3]
SwitchName=S2 Nodes=Node[201-202,205]
SwitchName=S3 Nodes=Node[304-306]
`

	slurmTreePayload = `
{
  "provider": {
    "name": "%s",
    "params": {
      "modelFileName": "../../tests/models/medium.yaml"
    }
  },
  "engine": {
    "name": "slurm"
  },
  "nodes": [
    {
      "region": "R1",
      "instances": {
        "1101": "n-1101",
        "1102": "n-1102",
        "1201": "n-1201",
        "1202": "n-1202",
        "1301": "n-1301",
        "1302": "n-1302",
        "1401": "n-1401",
        "1402": "n-1402",
        "1500": "n-CPU"
      }
    }
  ]
}
`
	slurmTreeConfig = `SwitchName=sw3 Switches=sw[21-22]
SwitchName=sw21 Switches=sw[11-12]
SwitchName=sw22 Switches=sw[13-14]
SwitchName=sw11 Nodes=n-[1101-1102]
SwitchName=sw12 Nodes=n-[1201-1202]
SwitchName=sw13 Nodes=n-[1301-1302]
SwitchName=sw14 Nodes=n-[1401-1402]
SwitchName=no-topology Nodes=n-CPU
`

	slurmTrimmedTreePayload = `
{
  "provider": {
    "name": "%s",
    "params": {
      "modelFileName": "../../tests/models/medium.yaml",
	  "trimTiers": 1
    }
  },
  "engine": {
    "name": "slurm"
  },
  "nodes": [
    {
      "region": "R1",
      "instances": {
        "1101": "n-1101",
        "1102": "n-1102",
        "1201": "n-1201",
        "1202": "n-1202",
        "1301": "n-1301",
        "1302": "n-1302",
        "1401": "n-1401",
        "1402": "n-1402",
        "1500": "n-CPU"
      }
    }
  ]
}
`
	slurmTrimmedTreeConfig = `SwitchName=sw21 Switches=sw[11-12]
SwitchName=sw22 Switches=sw[13-14]
SwitchName=sw11 Nodes=n-[1101-1102]
SwitchName=sw12 Nodes=n-[1201-1202]
SwitchName=sw13 Nodes=n-[1301-1302]
SwitchName=sw14 Nodes=n-[1401-1402]
SwitchName=no-topology Nodes=n-CPU
`

	slurmBlockPayload = `
{
  "provider": {
    "name": "%s",
    "params": {
      "modelFileName": "../../tests/models/large.yaml"
    }
  },
  "engine": {
    "name": "slurm",
	"params": {
      "plugin": "topology/block",
      "blockSizes": [8,16,32]
    }
  }
}
`
	slurmBlockConfig = `# block001=nvl-1-1
BlockName=block001 Nodes=srv[1101-1108]
# block002=nvl-1-2
BlockName=block002 Nodes=srv[1201-1208]
# block003=nvl-2-1
BlockName=block003 Nodes=srv[2101-2108]
# block004=nvl-2-2
BlockName=block004 Nodes=srv[2201-2208]
# block005=nvl-3-1
BlockName=block005 Nodes=srv[3101-3108]
# block006=nvl-3-2
BlockName=block006 Nodes=srv[3201-3208]
# block007=nvl-4-1
BlockName=block007 Nodes=srv[4101-4108]
# block008=nvl-4-2
BlockName=block008 Nodes=srv[4201-4208]
# block009=nvl-5-1
BlockName=block009 Nodes=srv[5101-5108]
# block010=nvl-5-2
BlockName=block010 Nodes=srv[5201-5208]
# block011=nvl-6-1
BlockName=block011 Nodes=srv[6101-6108]
# block012=nvl-6-2
BlockName=block012 Nodes=srv[6201-6208]
BlockSizes=8,16,32
`
	// graph engine returns compact JSON from instances embedded in the topology graph,
	// completed with the accelerator domain from the graph
	graphPayload = `
{
  "provider": {
    "name": "%s",
    "params": {
      "modelFileName": "small-tree.yaml"
    }
  },
  "engine": {
    "name": "graph"
  },
  "nodes": [
    {
      "region": "none",
      "instances": {
        "i-I21": "I21",
        "i-I22": "I22"
      }
    }
  ]
}
`
	graphInstancesJSON = `{
  "instances": [
    {
      "id": "i-I21",
      "labels": {
        "accelerator.topograph.run/domain": "nvl2",
        "topology.kubernetes.io/region": "none"
      },
      "network_layers": [
        "S2",
        "S1"
      ]
    },
    {
      "id": "i-I22",
      "labels": {
        "accelerator.topograph.run/domain": "nvl2",
        "topology.kubernetes.io/region": "none"
      },
      "network_layers": [
        "S2",
        "S1"
      ]
    }
  ]
}`
)

func TestServerLocal(t *testing.T) {
	port, err := test.GetAvailablePort()
	require.NoError(t, err)

	cfg := &config.Config{
		HTTP: config.Endpoint{
			Port: port,
		},
		RequestAggregationDelay: time.Second,
	}
	baseURL := fmt.Sprintf("http://localhost:%d", port)

	srv = initHttpServer(context.TODO(), cfg)
	defer srv.Stop(nil)
	go func() { _ = srv.Start() }()

	// let the server start
	time.Sleep(time.Second)

	testCases := []struct {
		name     string
		endpoint string
		provider string
		payload  string
		expected string
		metrics  []string
		jsonBody bool
	}{
		{
			name:     "Case 1: test invalid endpoint",
			endpoint: "invalid",
			expected: "404 page not found\n",
			metrics: []string{
				`topograph_http_request_duration_seconds_count\{from=".+",method="GET",path="/invalid",proto="HTTP/1\.1",status="404"\} 1`,
			},
		},
		{
			name:     "Case 2: test healthz endpoint",
			endpoint: "healthz",
			expected: "OK\n",
			metrics: []string{
				`topograph_http_request_duration_seconds_count\{from=".+",method="GET",path="/healthz",proto="HTTP/1\.1",status="200"\} 1`,
			},
		},
		{
			name:     "Case 3: send test request for tree topology",
			endpoint: "generate",
			provider: "test",
			payload:  simpleSlurmPayload,
			expected: simpleSlurmConfig,
			metrics: []string{
				`topograph_request_duration_seconds_count\{engine="slurm",provider="test",status="200"\} 1`,
				`topograph_http_request_duration_seconds_count\{from=".+",method="POST",path="/v1/generate",proto="HTTP/1\.1",status="202"\} 1`,
				`topograph_http_request_duration_seconds_count\{from=".+",method="GET",path="/v1/topology",proto="HTTP/1\.1",status="200"\} 1`,
				`topograph_http_request_duration_seconds_count\{from=".+",method="POST",path="/v1/lookup",proto="HTTP/1\.1",status="200"\} 1`,
			},
		},
		{
			name:     "Case 4: mock AWS request for tree topology",
			endpoint: "generate",
			provider: "aws-sim",
			payload:  slurmTreePayload,
			expected: slurmTreeConfig,
			metrics: []string{
				`topograph_request_duration_seconds_count\{engine="slurm",provider="aws-sim",status="200"\} 1`,
				`topograph_http_request_duration_seconds_count\{from=".+",method="POST",path="/v1/generate",proto="HTTP/1\.1",status="202"\} 2`,
				`topograph_http_request_duration_seconds_count\{from=".+",method="GET",path="/v1/topology",proto="HTTP/1\.1",status="200"\} 2`,
				`topograph_http_request_duration_seconds_count\{from=".+",method="POST",path="/v1/lookup",proto="HTTP/1\.1",status="200"\} 2`,
			},
		},
		{
			name:     "Case 5: mock AWS request for block topology",
			endpoint: "generate",
			provider: "aws-sim",
			payload:  slurmBlockPayload,
			expected: slurmBlockConfig,
		},
		{
			name:     "Case 6: mock GCP request for tree topology",
			endpoint: "generate",
			provider: "gcp-sim",
			payload:  slurmTreePayload,
			expected: slurmTreeConfig,
		},
		{
			name:     "Case 7: mock GCP request for trimmed tree topology",
			endpoint: "generate",
			provider: "gcp-sim",
			payload:  slurmTrimmedTreePayload,
			expected: slurmTrimmedTreeConfig,
		},
		{
			name:     "Case 8: mock Lambda request for tree topology",
			endpoint: "generate",
			provider: "lambdai-sim",
			payload:  slurmTreePayload,
			expected: slurmTreeConfig,
		},
		{
			name:     "Case 9: mock request for topology with invalid UID",
			endpoint: "topology",
			payload:  "invalid-uid",
			expected: "request ID invalid-uid not found\n",
			metrics: []string{
				`topograph_http_request_duration_seconds_count\{from=".+",method="GET",path="/v1/topology",proto="HTTP/1\.1",status="404"\} 1`,
			},
		},
		{
			name:     "Case 10: mock Dsx request for block topology",
			endpoint: "generate",
			provider: "dsx-sim",
			payload:  slurmBlockPayload,
			expected: slurmBlockConfig,
		},
		{
			name:     "Case 11: mock Dsx request for tree topology",
			endpoint: "generate",
			provider: "dsx-sim",
			payload:  slurmTreePayload,
			expected: slurmTreeConfig,
		},
		{
			name:     "Case 12: mock Dsx request for trimmed tree topology",
			endpoint: "generate",
			provider: "dsx-sim",
			payload:  slurmTrimmedTreePayload,
			expected: slurmTrimmedTreeConfig,
		},
		{
			name:     "Case 13: graph engine returns instances JSON",
			endpoint: "generate",
			provider: "test",
			payload:  graphPayload,
			expected: graphInstancesJSON,
			metrics: []string{
				// Cumulative HTTP metrics are omitted: they depend on how many prior generate cases
				// ran in the same TestServerLocal run (and subtests like -run Case_13 only see counts of 1).
				`topograph_request_duration_seconds_count\{engine="graph",provider="test",status="200"\} 1`,
			},
			jsonBody: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.endpoint {
			case "invalid":
				testInvalid(t, baseURL, tc.expected, tc.metrics)
			case "healthz":
				testHealthz(t, baseURL, tc.expected, tc.metrics)
			case "generate":
				testGenerate(t, baseURL, fmt.Sprintf(tc.payload, tc.provider), tc.expected, tc.metrics, tc.jsonBody)
			case "topology":
				testTopology(t, baseURL, tc.payload, tc.expected, http.StatusNotFound, tc.metrics)
			default:
				t.Errorf("unsupported endpoint %s", tc.endpoint)
			}
		})
	}
}

func testInvalid(t *testing.T, baseURL, expected string, metrics []string) {
	resp, err := http.Get(baseURL + "/invalid")
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, expected, string(body))

	checkMetrics(t, baseURL, metrics)
}

func testHealthz(t *testing.T, baseURL, expected string, metrics []string) {
	resp, err := http.Get(baseURL + "/healthz")
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, expected, string(body))

	checkMetrics(t, baseURL, metrics)
}

func testGenerate(t *testing.T, baseURL, payload, expected string, metrics []string, jsonBody bool) {
	// send topology request
	resp, err := http.Post(baseURL+"/v1/generate", "application/json", bytes.NewBuffer([]byte(payload)))
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	out := string(body)
	resp.Body.Close()

	// retrieve topology config
	params := url.Values{}
	params.Add("uid", out)
	fullURL := fmt.Sprintf("%s?%s", baseURL+"/v1/topology", params.Encode())

	for i := range 5 {
		time.Sleep(time.Second)
		resp, err = http.Get(fullURL)
		require.NoError(t, err)

		if resp.StatusCode == http.StatusOK {
			break
		}

		resp.Body.Close()
		if i == 4 {
			t.Errorf("timeout")
		}
	}

	require.NoError(t, err)
	defer resp.Body.Close()

	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)

	if jsonBody {
		require.JSONEq(t, expected, string(body))
	} else {
		require.Equal(t, stringToLineMap(expected), stringToLineMap(string(body)))
	}

	// Check lookup endpoint
	testLookup(t, baseURL, payload, expected, http.StatusOK, jsonBody)

	checkMetrics(t, baseURL, metrics)
}

func testTopology(t *testing.T, baseURL, uid, expected string, expectedResponse int, metrics []string) {
	resp, err := http.Get(baseURL + "/v1/topology?uid=" + uid)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, expectedResponse, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, expected, string(body))

	checkMetrics(t, baseURL, metrics)
}

func testLookup(t *testing.T, baseURL, payload, expected string, expectedResponse int, jsonBody bool) {
	resp, err := http.Post(baseURL+"/v1/lookup", "application/json", bytes.NewBuffer([]byte(payload)))
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, expectedResponse, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if jsonBody {
		require.JSONEq(t, expected, string(body))
	} else {
		require.Equal(t, stringToLineMap(expected), stringToLineMap(string(body)))
	}
}

func checkMetrics(t *testing.T, baseURL string, metrics []string) {
	resp, err := http.Get(baseURL + "/metrics")
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	text := string(body)

	for _, metric := range metrics {
		matched, err := regexp.MatchString(metric, text)
		require.NoError(t, err)
		if !matched {
			t.Errorf("missing metrics %q", metric)
		}
	}
}

func stringToLineMap(str string) map[string]struct{} {
	m := make(map[string]struct{})
	for line := range strings.SplitSeq(str, "\n") {
		if len(line) != 0 {
			m[line] = struct{}{}
		}
	}

	return m
}

func TestReadRequest(t *testing.T) {
	oldSrv := srv
	t.Cleanup(func() { srv = oldSrv })
	configuredProvider := topology.Provider{
		Name:   "test",
		Creds:  map[string]any{"apiKey": "fake-config-key"},
		Params: map[string]any{"apiUrl": "https://configured.example.invalid", "configOnly": true},
	}
	configuredEngine := topology.Engine{Name: "slurm", Params: map[string]any{"configOnly": true}}
	srv = &HttpServer{cfg: &config.Config{
		Provider: topology.Provider{Name: configuredProvider.Name, Params: configuredProvider.Params}, Credentials: configuredProvider.Creds,
		Engine: configuredEngine,
	}}
	testCases := []struct {
		name              string
		payload           string
		provider          topology.Provider
		engine            topology.Engine
		nodes             []topology.ComputeInstances
		err               string
		configuredRefresh bool
	}{
		{
			name:              "empty body",
			configuredRefresh: true,
			provider:          configuredProvider,
			engine:            configuredEngine,
		},
		{
			name:              "omitted sections",
			configuredRefresh: true,
			payload:           `{}`,
			provider:          configuredProvider,
			engine:            configuredEngine,
		},
		{
			name:              "null sections",
			configuredRefresh: true,
			payload:           `{"provider":null,"engine":null}`,
			provider:          configuredProvider,
			engine:            configuredEngine,
		},
		{
			name:              "empty sections",
			configuredRefresh: true,
			payload:           `{"provider":{},"engine":{}}`,
			provider:          configuredProvider,
			engine:            configuredEngine,
		},
		{
			name:              "empty fields",
			configuredRefresh: true,
			payload:           `{"provider":{"name":"","creds":{},"params":{}},"engine":{"name":"","params":{}}}`,
			provider:          configuredProvider,
			engine:            configuredEngine,
		},
		{
			name:     "node list alone uses full configuration",
			payload:  `{"nodes":[{"instances":{"instance-a":"node-a"}}]}`,
			provider: configuredProvider,
			engine:   configuredEngine,
			nodes:    []topology.ComputeInstances{{Instances: map[string]string{"instance-a": "node-a"}}},
		},
		{
			name:    "credentials alone cannot inherit provider or engine",
			payload: `{"provider":{"creds":{"apiKey":"fake-request-key"}}}`,
			err:     "no provider given for topology request",
		},
		{
			name:    "provider with empty engine cannot inherit configured engine",
			payload: `{"provider":{"name":"test"},"engine":{}}`,
			err:     "no engine given for topology request",
		},
		{
			name:    "engine with empty provider cannot inherit configured provider",
			payload: `{"provider":{},"engine":{"name":"graph"}}`,
			err:     "no provider given for topology request",
		},
		{
			name:     "names alone do not inherit",
			payload:  `{"provider":{"name":"test"},"engine":{"name":"slurm"}}`,
			provider: topology.Provider{Name: "test"},
			engine:   topology.Engine{Name: "slurm"},
		},
		{
			name:    "provider alone cannot inherit configured engine",
			payload: `{"provider":{"name":"test"}}`,
			err:     "no engine given for topology request",
		},
		{
			name:    "engine alone cannot inherit configured provider or credentials",
			payload: `{"engine":{"name":"graph"}}`,
			err:     "no provider given for topology request",
		},
		{
			name:     "request endpoint without credentials",
			payload:  `{"provider":{"name":"test","params":{"apiUrl":"https://request.example.invalid"}},"engine":{"name":"slurm"}}`,
			provider: topology.Provider{Name: "test", Params: map[string]any{"apiUrl": "https://request.example.invalid"}},
			engine:   topology.Engine{Name: "slurm"},
		},
		{
			name:     "request credentials without parameters",
			payload:  `{"provider":{"name":"test","creds":{"apiKey":"fake-request-key"}},"engine":{"name":"slurm"}}`,
			provider: topology.Provider{Name: "test", Creds: map[string]any{"apiKey": "fake-request-key"}},
			engine:   topology.Engine{Name: "slurm"},
		},
		{
			name:     "complete request",
			payload:  `{"provider":{"name":"test","creds":{"apiKey":"fake-request-key"},"params":{"apiUrl":"https://request.example.invalid"}},"engine":{"name":"slurm","params":{"plugin":"topology/block"}}}`,
			provider: topology.Provider{Name: "test", Creds: map[string]any{"apiKey": "fake-request-key"}, Params: map[string]any{"apiUrl": "https://request.example.invalid"}},
			engine:   topology.Engine{Name: "slurm", Params: map[string]any{"plugin": "topology/block"}},
		},
		{
			name:    "provider parameters require name",
			payload: `{"provider":{"params":{"apiUrl":"https://request.example.invalid"}}}`,
			err:     "no provider given for topology request",
		},
		{
			name:    "provider credentials require name",
			payload: `{"provider":{"creds":{"apiKey":"fake-request-key"}}}`,
			err:     "no provider given for topology request",
		},
		{
			name:    "engine parameters alone require provider",
			payload: `{"engine":{"params":{"plugin":"topology/block"}}}`,
			err:     "no provider given for topology request",
		},
		{
			name:    "engine parameters require name",
			payload: `{"provider":{"name":"test"},"engine":{"params":{"plugin":"topology/block"}}}`,
			err:     "no engine given for topology request",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/generate", strings.NewReader(tc.payload))
			w := httptest.NewRecorder()
			req := readRequest(w, r)
			if tc.err != "" {
				require.Nil(t, req)
				require.Equal(t, http.StatusBadRequest, w.Code)
				require.Equal(t, tc.err+"\n", w.Body.String())
				return
			}
			require.NotNil(t, req)
			require.Equal(t, tc.provider, req.Provider)
			require.Equal(t, tc.engine, req.Engine)
			require.Equal(t, tc.nodes, req.Nodes)
			require.Equal(t, tc.configuredRefresh, req.configuredRefresh)
		})
	}
}

func readInvalidRequest(t *testing.T, payload, msg string) {
	r := &http.Request{
		Method: http.MethodPost,
		Body:   io.NopCloser(bytes.NewBuffer([]byte(payload))),
	}
	w := httptest.NewRecorder()

	req := readRequest(w, r)
	require.Nil(t, req)
	require.Equal(t, http.StatusBadRequest, w.Result().StatusCode)
	require.Equal(t, msg, w.Body.String())
}

func TestReadInvalidRequest(t *testing.T) {

	srv = &HttpServer{
		cfg: &config.Config{},
	}
	testCases := []struct {
		name    string
		payload string
		message string
	}{
		{
			name:    "Test validate with an empty provider",
			payload: "",
			message: "no provider given for topology request\n",
		},
		{
			name: "Test validate with an empty engine",
			payload: `{
				"provider": {
					"name": "test"
				}
			}`,
			message: "no engine given for topology request\n",
		},
		{
			name: "Test validate with an invalid provider",
			payload: `{
				"provider": {
					"name": "mytestprovider"
				}
			}`,
			message: "unsupported provider mytestprovider\n",
		},
		{
			name: "Test validate with an invalid engine",
			payload: `{
				"provider": {
					"name": "test"
				},
				"engine": {
					"name": "mytestengine"
				}
			}`,
			message: "unsupported engine mytestengine\n",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			readInvalidRequest(t, tc.payload, tc.message)
		})
	}
}

func TestHttpServerStopIdempotent(t *testing.T) {
	port, err := test.GetAvailablePort()
	require.NoError(t, err)
	s := initHttpServer(context.Background(), &config.Config{
		HTTP: config.Endpoint{Port: port},
	})

	// sequential repeated calls must not panic
	s.Stop(nil)
	s.Stop(nil)

	// concurrent calls must not panic
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			s.Stop(nil)
		})
	}
	wg.Wait()
}

func TestWriteResultResponseIsPlainText(t *testing.T) {
	queue := NewTrailingDelayQueue(nil, time.Hour)
	defer queue.Shutdown()
	// Bodies that content sniffing would take for HTML.
	queue.store.Add("done", &Completion{Status: http.StatusOK, Ret: []byte("<html><body>topology</body></html>")})
	queue.store.Add("pending", &Completion{Status: http.StatusAccepted, Message: "<html>pending"})

	saved := srv
	defer func() { srv = saved }()
	srv = &HttpServer{async: &asyncController{queue: queue}}

	testCases := []struct {
		uid    string
		status int
		body   string
	}{
		{uid: "done", status: http.StatusOK, body: "<html><body>topology</body></html>"},
		{uid: "pending", status: http.StatusAccepted, body: "<html>pending"},
		{uid: "<html>missing", status: http.StatusNotFound, body: "request ID <html>missing not found\n"},
	}
	for _, tc := range testCases {
		t.Run(tc.uid, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeResultResponse(tc.uid, rec)
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.body, rec.Body.String())
			require.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
			require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		})
	}
}

// captureKlog sends klog output to a buffer for the rest of the test.
func captureKlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&buf)
	t.Cleanup(func() {
		klog.SetOutput(os.Stderr)
		klog.LogToStderr(true)
	})
	return &buf
}

func TestReadRequestRejectsWithoutLoggingClientInput(t *testing.T) {
	srv = &HttpServer{cfg: &config.Config{}}
	logs := captureKlog(t)
	// At -v=4 so a verbose dump logged before validate would show up too.
	setKlogVerbosity(t, "4")

	// A provider name carrying a line break and a fake klog header.
	payload := `{"provider":{"name":"test\nE1027 00:00:00.000000 1 forged.go:1] FORGED"},"engine":{"name":"slurm"}}`
	r := &http.Request{Method: http.MethodPost, Body: io.NopCloser(strings.NewReader(payload))}
	rec := httptest.NewRecorder()
	require.Nil(t, readRequest(rec, r))
	klog.Flush()

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.NotContains(t, logs.String(), "FORGED", "a rejected request is not logged")
}

func TestReadRequestRejectsOversizedBody(t *testing.T) {
	srv = &HttpServer{cfg: &config.Config{}}

	body := bytes.Repeat([]byte(" "), maxRequestBodyBytes+1)
	r := httptest.NewRequest(http.MethodPost, "/v1/generate", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	require.Nil(t, readRequest(rec, r))

	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Equal(t, fmt.Sprintf("Request body exceeds %d bytes\n", maxRequestBodyBytes), rec.Body.String())
}

func TestReadRequestVerboseDumpCannotForgeLines(t *testing.T) {
	srv = &HttpServer{cfg: &config.Config{}}
	logs := captureKlog(t)
	setKlogVerbosity(t, "4")

	// A valid request whose engine parameter carries a line break and a fake
	// klog header.
	payload := `{"provider":{"name":"test"},"engine":{"name":"slurm","params":{"plugin":"x\nE1027 00:00:00.000000 1 forged.go:1] FORGED\u001b[31m"}}}`
	r := &http.Request{Method: http.MethodPost, Body: io.NopCloser(strings.NewReader(payload))}
	require.NotNil(t, readRequest(httptest.NewRecorder(), r))
	klog.Flush()

	// The dump is logged with %q, so it is a single klog entry: every physical
	// line is a klog entry, and the forged text stays inside the quoted dump.
	header := regexp.MustCompile(`^[IWEF]\d{4} \d{2}:\d{2}:\d{2}\.\d{6} +\d+ [^ ]+:\d+\] `)
	forged := 0
	for line := range strings.SplitSeq(strings.TrimSuffix(logs.String(), "\n"), "\n") {
		require.False(t, strings.HasPrefix(line, "E1027"), "client input started a log line: %q", line)
		require.Regexp(t, header, line)
		if strings.Contains(line, "FORGED") {
			forged++
			require.Contains(t, line, `Parameters: [plugin:x\\nE1027`, "unexpected line: %q", line)
		}
	}
	require.Equal(t, 1, forged, "the verbose dump logs the parameter once")

	// Terminal control characters are escaped too, not only line breaks.
	require.NotContains(t, logs.String(), "\x1b", "a raw control character reached the log")
	require.Contains(t, logs.String(), `\x1b[31m`)
}

// setKlogVerbosity sets klog's -v for the rest of the test.
func setKlogVerbosity(t *testing.T, level string) {
	t.Helper()
	fs := flag.NewFlagSet("klog", flag.ContinueOnError)
	klog.InitFlags(fs)
	require.NoError(t, fs.Set("v", level))
	t.Cleanup(func() { _ = fs.Set("v", "0") })
}

func TestReadRequestLogsSummaryAtDefaultVerbosity(t *testing.T) {
	srv = &HttpServer{cfg: &config.Config{}}
	logs := captureKlog(t)

	payload := `{"provider":{"name":"test"},"engine":{"name":"slurm"},` +
		`"nodes":[{"region":"r1","instances":{"i1":"n1","i2":"n2"}},{"region":"r2","instances":{"i3":"n3"}}]}`
	r := &http.Request{Method: http.MethodPost, Body: io.NopCloser(strings.NewReader(payload))}
	_ = readRequest(httptest.NewRecorder(), r)
	klog.Flush()

	require.Contains(t, logs.String(), `"Topology request" provider="test" engine="slurm" regions=2 nodes=3`)
	require.NotContains(t, logs.String(), "TopologyRequest:", "the full request is only logged at verbosity 4")
}

func TestWriteResultResponseRejectsUnexpectedResultType(t *testing.T) {
	queue := NewTrailingDelayQueue(nil, time.Hour)
	defer queue.Shutdown()
	queue.store.Add("done", &Completion{Status: http.StatusOK, Ret: "not bytes"})

	saved := srv
	defer func() { srv = saved }()
	srv = &HttpServer{async: &asyncController{queue: queue}}
	logs := captureKlog(t)

	rec := httptest.NewRecorder()
	require.NotPanics(t, func() { writeResultResponse("done", rec) })
	klog.Flush()
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, "unexpected result type\n", rec.Body.String())
	require.Contains(t, logs.String(), `request ID "done" has an unexpected result type string`)
}

// A request ID containing a line break is logged in quoted form and does not
// split the log entry across lines.
func TestWriteResultResponseQuotesRequestIDInLog(t *testing.T) {
	const uid = "bad\nE1027 00:00:00.000000 1 extra.go:1] EXTRA"

	queue := NewTrailingDelayQueue(nil, time.Hour)
	defer queue.Shutdown()
	queue.store.Add(uid, &Completion{Status: http.StatusOK, Ret: "not bytes"})

	saved := srv
	defer func() { srv = saved }()
	srv = &HttpServer{async: &asyncController{queue: queue}}
	logs := captureKlog(t)

	rec := httptest.NewRecorder()
	writeResultResponse(uid, rec)
	klog.Flush()

	require.NotContains(t, rec.Body.String(), "EXTRA", "the request ID is not echoed to the client")
	header := regexp.MustCompile(`^[IWEF]\d{4} \d{2}:\d{2}:\d{2}\.\d{6} +\d+ [^ ]+:\d+\] `)
	// klog may write one error to several severity outputs, so check every
	// physical line: each is a whole klog entry with the quoted ID.
	for line := range strings.SplitSeq(strings.TrimSuffix(logs.String(), "\n"), "\n") {
		require.Regexp(t, header, line, "the request ID must not split the log entry")
		require.False(t, strings.HasPrefix(line, "E1027"), "client input started its own log line: %q", line)
		require.Contains(t, line, `request ID "bad\nE1027 00:00:00.000000 1 extra.go:1] EXTRA"`)
	}
}

// A request that selects a different component uses only request parameters.
func TestReadRequestDifferentComponent(t *testing.T) {
	oldSrv := srv
	t.Cleanup(func() { srv = oldSrv })
	srv = &HttpServer{
		cfg: &config.Config{
			Provider: topology.Provider{Name: "test", Params: map[string]any{"p": 1}},
			Engine:   topology.Engine{Name: "slurm", Params: map[string]any{"e": 1}},
		},
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/generate", strings.NewReader(
		`{"provider":{"name":"test","params":{"p":2}},"engine":{"name":"graph"}}`))
	req := readRequest(httptest.NewRecorder(), r)
	require.NotNil(t, req)
	require.Equal(t, topology.Provider{Name: "test", Params: map[string]any{"p": float64(2)}}, req.Provider)
	require.Equal(t, topology.Engine{Name: "graph"}, req.Engine)
}
