// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// This file exists only to validate the code scanning ruleset rule (TAS-52).
// It intentionally contains insecure code. Do not merge.
package server

import (
	"crypto/tls"
	"net/http"
	"os"
	"os/exec"
)

// tas52Run executes a command named by the query string.
//nolint:unused // intentional, TAS-52 test
func tas52Run(w http.ResponseWriter, r *http.Request) {
	out, _ := exec.Command(r.URL.Query().Get("cmd")).CombinedOutput()
	_, _ = w.Write(out)
}

// tas52Read returns a file named by the query string.
//nolint:unused // intentional, TAS-52 test
func tas52Read(w http.ResponseWriter, r *http.Request) {
	data, _ := os.ReadFile(r.URL.Query().Get("file"))
	_, _ = w.Write(data)
}

// tas52Client skips TLS certificate verification.
//nolint:unused // intentional, TAS-52 test
func tas52Client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
}
