#!/usr/bin/env bash

#
#       ███╗   ██╗██╗██╗  ██╗ █████╗ ██████╗ ███████╗
#       ████╗  ██║██║██║  ██║██╔══██╗██╔══██╗██╔════╝
#       ██╔██╗ ██║██║███████║███████║██████╔╝███████╗
#       ██║╚██╗██║██║██╔══██║██╔══██║██╔══██╗╚════██║
#       ██║ ╚████║██║██║  ██║██║  ██║██║  ██║███████║
#       ╚═╝  ╚═══╝╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚══════╝
#       DRAFTED BY [https://nih.ar] ON 11-11-2026
#       SOURCE [gen-index.sh] LAST MODIFIED ON 29-12-2026
#

# Prints the "Function index" for ARCHITECTURE.md: every non-test Go file with
# its top-level types and functions (methods shown as Type.Method).
# Refresh after code changes:   ./scripts/gen-index.sh
set -euo pipefail
cd "$(dirname "$0")/.."
find cmd internal -name '*.go' ! -name '*_test.go' | sort | while read -r f; do
  syms=$( (grep -E '^(func|type) ' "$f" || true) \
    | sed -E 's/^type ([A-Za-z0-9_]+).*/\1/; s/^func \([a-z]+ \*?([A-Za-z0-9_]+)\) ([A-Za-z0-9_]+).*/\1.\2/; s/^func ([A-Za-z0-9_]+).*/\1/' \
    | tr '\n' ' ' | sed -E 's/ +$//')
  echo "- \`$f\`: ${syms:-—}"
done
