#!/usr/bin/env bash
set -euo pipefail

dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
docker compose -f "$dir/docker-compose.yaml" config --quiet
exec docker compose -f "$dir/docker-compose.yaml" up -d --build
