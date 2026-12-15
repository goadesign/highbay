#!/usr/bin/env bash
# Each Integration job selects its group with HIGHBAY_UX_SCENARIO_GROUP.
set -euo pipefail
exec </dev/null

go test -race -count=1 -timeout 10m -json -tags browser \
  -run '^TestUXScenariosInBrowser$' ./internal/project \
    | go run ./.github/scripts/testcheck/main.go
