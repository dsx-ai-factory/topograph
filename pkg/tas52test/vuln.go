// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package tas52test exists only to validate the code scanning ruleset rule
// (TAS-52). It intentionally contains a command injection. Do not merge.
package tas52test

import (
	"net/http"
	"os/exec"
)

// Handler runs a command taken straight from the query string.
func Handler(w http.ResponseWriter, r *http.Request) {
	out, _ := exec.Command("sh", "-c", r.URL.Query().Get("cmd")).CombinedOutput() //nolint:gosec
	_, _ = w.Write(out)
}
