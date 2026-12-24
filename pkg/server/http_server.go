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
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/pkg/config"
	"github.com/dsx-ai-factory/topograph/pkg/metrics"
	"github.com/dsx-ai-factory/topograph/pkg/providers/test"
	"github.com/dsx-ai-factory/topograph/pkg/registry"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type HttpServer struct {
	ctx      context.Context
	cfg      *config.Config
	srv      *http.Server
	async    *asyncController
	stopOnce sync.Once
}

type asyncController struct {
	queue *TrailingDelayQueue
}

var srv *HttpServer

// maxRequestBodyBytes caps a topology request body. A request lists every node
// of the cluster, so this leaves room for very large clusters while keeping a
// client from making the server buffer an unbounded body.
const maxRequestBodyBytes = 32 << 20

func InitHttpServer(ctx context.Context, cfg *config.Config) {
	srv = initHttpServer(ctx, cfg)
}

// responseRecorder wraps ResponseWriter to capture status code
type responseRecorder struct {
	http.ResponseWriter
	statusCode int
}

// Override WriteHeader to capture status code
func (rw *responseRecorder) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

// LoggingMiddleware logs request/response details
func LoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &responseRecorder{ResponseWriter: w, statusCode: http.StatusOK}
		next.ServeHTTP(rec, r)
		duration := time.Since(start)
		from, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			from = r.RemoteAddr
		}
		var logf func(string, ...any)
		switch r.URL.Path {
		case "/healthz", "/metrics":
			logf = klog.V(5).Infof
		default:
			if rec.statusCode >= 200 && rec.statusCode < 300 {
				logf = klog.Infof
			} else {
				logf = klog.Errorf
			}
		}
		logf("%s %s %s status %d duration %s from %s", r.Proto, r.Method, r.URL.Path, rec.statusCode, duration.String(), from)
		metrics.AddHttpRequest(r.Method, r.URL.Path, r.Proto, from, rec.statusCode, duration)
	})
}

func initHttpServer(ctx context.Context, cfg *config.Config) *HttpServer {
	mux := http.NewServeMux()

	mux.HandleFunc("/v1/generate", generate)
	mux.HandleFunc("/v1/topology", getresult)
	mux.HandleFunc("/v1/lookup", lookup)
	mux.HandleFunc("/healthz", healthz)
	mux.Handle("/metrics", promhttp.Handler())

	return &HttpServer{
		ctx: ctx,
		cfg: cfg,
		srv: &http.Server{
			Addr:    fmt.Sprintf(":%d", cfg.HTTP.Port),
			Handler: LoggingMiddleware(mux),
		},
		async: &asyncController{
			queue: NewTrailingDelayQueue(processRequest, cfg.RequestAggregationDelay),
		},
	}
}

func GetRunGroup() (func() error, func(error)) {
	return srv.Start, srv.Stop
}

func (s *HttpServer) Start() error {
	if s.cfg.HTTP.SSL {
		klog.Infof("Starting HTTPS server on port %d", s.cfg.HTTP.Port)
		return s.srv.ListenAndServeTLS(s.cfg.SSL.Cert, s.cfg.SSL.Key)
	}
	klog.Infof("Starting HTTP server on port %d", s.cfg.HTTP.Port)
	return s.srv.ListenAndServe()
}

func (s *HttpServer) Stop(err error) {
	s.stopOnce.Do(func() {
		klog.Infof("Stopping HTTP server: %v", err)
		if err := s.srv.Shutdown(s.ctx); err != nil {
			klog.Errorf("Error during HTTP server shutdown: %v", err)
		}
		s.async.queue.Shutdown()
		klog.Infof("Stopped HTTP server")
	})
}

func healthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK\n"))
}

type generationRequest struct {
	*topology.Request
	configuredRefresh bool
}

func generate(w http.ResponseWriter, r *http.Request) {
	tr := readRequest(w, r)
	if tr == nil {
		return
	}

	// Check for test provider short-circuit [test cases handling]
	if test.HandleTestProviderRequest(w, tr.Request) {
		return
	}

	uid, err := srv.async.queue.Submit(tr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte(uid))
}

func readRequest(w http.ResponseWriter, r *http.Request) *generationRequest {
	start := time.Now()

	if r.Method != http.MethodPost {
		return httpError(w, "", "", "Invalid request method", http.StatusMethodNotAllowed, time.Since(start))
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		if maxErr := (*http.MaxBytesError)(nil); errors.As(err, &maxErr) {
			return httpError(w, "", "", fmt.Sprintf("Request body exceeds %d bytes", maxErr.Limit), http.StatusRequestEntityTooLarge, time.Since(start))
		}
		return httpError(w, "", "", "Unable to read request body", http.StatusInternalServerError, time.Since(start))
	}
	defer func() { _ = r.Body.Close() }()

	tr, err := topology.GetTopologyRequest(body)
	if err != nil {
		return httpError(w, "", "", err.Error(), http.StatusBadRequest, time.Since(start))
	}

	// Use config only when the entire provider/credentials/engine selection is empty.
	// A request that supplies any of it must supply all required fields itself.
	usesConfig := tr.Provider.Name == "" && len(tr.Provider.Creds) == 0 && len(tr.Provider.Params) == 0 &&
		tr.Engine.Name == "" && len(tr.Engine.Params) == 0
	if usesConfig {
		tr.Provider = topology.Provider{
			Name:   srv.cfg.Provider.Name,
			Creds:  srv.cfg.Credentials,
			Params: srv.cfg.Provider.Params,
		}
		tr.Engine = topology.Engine{
			Name:   srv.cfg.Engine.Name,
			Params: srv.cfg.Engine.Params,
		}
	}

	if err = validate(tr); err != nil {
		return httpError(w, tr.Provider.Name, tr.Engine.Name, err.Error(), http.StatusBadRequest, time.Since(start))
	}

	// Logged after validate, so the provider and engine names are registered
	// names, not raw client input. The full request lists every node, so only
	// a summary is logged by default; String escapes line breaks in the
	// client's values so the verbose dump cannot forge log lines.
	nodes := 0
	for _, ci := range tr.Nodes {
		nodes += len(ci.Instances)
	}
	klog.InfoS("Topology request", "provider", tr.Provider.Name, "engine", tr.Engine.Name, "regions", len(tr.Nodes), "nodes", nodes)
	if v := klog.V(4); v.Enabled() {
		v.Infof("Topology request: %q", tr.String())
	}

	return &generationRequest{Request: tr, configuredRefresh: usesConfig && len(tr.Nodes) == 0}
}

func validate(tr *topology.Request) error {
	_, exists := registry.Providers[tr.Provider.Name]
	if !exists {
		switch tr.Provider.Name {
		case "":
			return fmt.Errorf("no provider given for topology request")
		default:
			return fmt.Errorf("unsupported provider %s", tr.Provider.Name)
		}
	}

	_, exists = registry.Engines[tr.Engine.Name]
	if !exists {
		switch tr.Engine.Name {

		// case common.EngineSLURM, common.EngineTest:
		// 	//nop
		// case common.EngineK8S:
		// 	for _, key := range []string{common.KeyTopoConfigPath, common.KeyTopoConfigmapName, common.KeyTopoConfigmapNamespace} {
		// 		if _, ok := tr.Engine.Params[key]; !ok {
		// 			return fmt.Errorf("missing %q parameter", key)
		// 		}
		// 	}
		case "":
			return fmt.Errorf("no engine given for topology request")
		default:
			return fmt.Errorf("unsupported engine %s", tr.Engine.Name)
		}
	}
	// TODO: Validate K8s params
	// This might be moved elsewhere in the flow

	return nil
}

func getresult(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "invalid request method", http.StatusMethodNotAllowed)
		return
	}

	uid := r.URL.Query().Get(topology.KeyUID)
	if len(uid) == 0 {
		http.Error(w, "must specify request uid", http.StatusBadRequest)
		return
	}

	writeResultResponse(uid, w)
}

func writeResultResponse(uid string, w http.ResponseWriter) {
	res := srv.async.queue.Get(uid)

	// The result is plain text (or JSON) and never meant to be rendered, so
	// say so instead of letting the client sniff the content type. http.Error
	// sets the same headers for the error branch.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	switch res.Status {
	case http.StatusOK:
		// The queue stores whatever its handler returns, so check the type
		// rather than panic on a handler that returns something else.
		data, ok := res.Ret.([]byte)
		if !ok {
			klog.Errorf("request ID %q has an unexpected result type %T", uid, res.Ret)
			http.Error(w, "unexpected result type", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(res.Status)
		_, _ = w.Write(data)
	case http.StatusAccepted:
		w.WriteHeader(res.Status)
		_, _ = w.Write([]byte(res.Message))
	default:
		http.Error(w, res.Message, res.Status)
	}
}

func httpError(w http.ResponseWriter, provider, engine, msg string, code int, duration time.Duration) *generationRequest {
	metrics.AddTopologyRequest(provider, engine, code, duration)
	http.Error(w, msg, code)
	return nil
}

func lookup(w http.ResponseWriter, r *http.Request) {
	tr := readRequest(w, r)
	if tr == nil {
		return
	}

	hash, err := tr.Hash()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	writeResultResponse(hash, w)
}
