//go:build js && wasm

package main

import "testing"

// TestMainBuildsUnderWasm gives cmd/webui a test binary so
// scripts/run-wasm-tests.sh builds and runs it under Node, catching package
// init or import breakage that only shows up for GOOS=js GOARCH=wasm.
func TestMainBuildsUnderWasm(t *testing.T) {}
