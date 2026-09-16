#!/usr/bin/env sh
# Regenerate THIRD_PARTY_NOTICES.md from the modules linked into the binary.
set -eu
export LC_ALL=C # deterministic sort order across machines
cd "$(dirname "$0")/.."
out=THIRD_PARTY_NOTICES.md
{
  echo "# Third-party notices"
  echo
  echo "pilore links the following modules. Their licenses are reproduced below."
  echo "Regenerate with \`scripts/notices.sh\`."
  go list -deps -f '{{if and .Module (not .Standard) (not .Module.Main)}}{{.Module.Path}} {{.Module.Version}}{{end}}' ./cmd/pilore | sort -u |
  while read -r mod ver; do
    dir=$(go list -m -f '{{.Dir}}' "$mod")
    lic=$(ls "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* 2>/dev/null | head -1)
    echo
    echo "---"
    echo
    echo "## $mod $ver"
    echo
    if [ -n "$lic" ]; then
      echo '```'
      cat "$lic"
      echo '```'
    else
      echo "_No license file in module root; see the module's repository._"
    fi
  done
} > "$out"
echo "wrote $out ($(grep -c '^## ' "$out") modules)"
