#!/usr/bin/env bash
# Builds the provider into ./bin and writes ./dev.tofurc, a tofu CLI config
# whose dev_overrides serve that binary. Both are gitignored.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
bin="$root/bin"
rc="$root/dev.tofurc"

mkdir -p "$bin"
echo "building $bin/terraform-provider-hindsight" >&2
(cd "$root" && go build -o "$bin/terraform-provider-hindsight" .)

cat >"$rc" <<EOF
provider_installation {
  dev_overrides {
    "registry.opentofu.org/theseus/hindsight" = "$bin"
  }
  direct {}
}
EOF
echo "wrote $rc" >&2

echo "export TF_CLI_CONFIG_FILE=$rc"
