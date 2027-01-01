// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Module streampool/bench is an isolated benchmark module for head-to-head
// comparisons of streampool against other concurrency / worker-pool frameworks.
// It lives in its own module so the third-party frameworks it pulls in (and
// their licenses) never enter the main streampool module's dependency graph.
module github.com/petenewcomb/streampool/bench

go 1.26.0

require (
	github.com/HdrHistogram/hdrhistogram-go v1.4.0
	github.com/petenewcomb/streampool v0.0.1
	github.com/stretchr/testify v1.11.1
	golang.org/x/sys v0.37.0
)

require (
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/klauspost/cpuid/v2 v2.3.0 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/petenewcomb/atomic128-go v0.3.0 // indirect
	github.com/pmezard/go-difflib v1.0.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/petenewcomb/streampool => ../
