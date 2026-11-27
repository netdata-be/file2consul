#!/bin/sh
# Build all executables into the current directory.
set -e
cd "$(dirname "$0")"
go build -o . ./cmd/...
