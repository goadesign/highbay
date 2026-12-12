#!/usr/bin/env bash
# The producer runs every scenario. Browser CI jobs set the group to run.
set -euo pipefail
exec </dev/null

go test -race -count=1 -timeout 10m -json -tags browser \
  -run '^TestUXScenariosInBrowser$' ./internal/project \
    | go run ./.github/scripts/testcheck/main.go
