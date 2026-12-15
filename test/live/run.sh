#!/usr/bin/env bash
# Live test against your own Cloudflare account, on a server of your own.
#
#   cp test/live/.env.example test/live/.env   # fill it in, then chmod 600
#   test/live/run.sh            # run the test; it cleans up after itself
#   test/live/run.sh cleanup    # remove only the exact run recorded in work/report.json
#
# Needs Go 1.27 and Docker with the compose plugin. The token stays in
# test/live/.env (ignored by git), or in the environment, and in
# work/secrets while the test runs.
set -euo pipefail
cd "$(dirname "$0")"

# Values already set in the environment win, so the token can come from a
# secret store (such as a CI or cloud environment's secret variables)
# instead of a file. Whatever is missing is read from .env.
keys=(CLOUDFLARE_API_TOKEN CLOUDFLARE_ACCOUNT_ID CLOUDFLARE_ZONE_ID LIVE_TEST_DOMAIN)
missing=0
for key in "${keys[@]}"; do [[ -n "${!key:-}" ]] || missing=1; done

if [[ $missing == 1 ]]; then
  if [[ ! -f .env ]]; then
    echo "Copy .env.example to .env in $(pwd), fill it in and run chmod 600 .env" >&2
    exit 1
  fi
  if [[ -n "$(find .env -perm /077)" ]]; then
    echo ".env can be read by other users. Run: chmod 600 $(pwd)/.env" >&2
    exit 1
  fi
  if git -C ../.. ls-files --error-unmatch test/live/.env >/dev/null 2>&1; then
    echo "test/live/.env is tracked by git. Remove it from git before going on." >&2
    exit 1
  fi
  # Read only the four expected keys, as plain values. Nothing in the file
  # is run as a command, and nothing is echoed.
  while IFS='=' read -r key value; do
    case "$key" in
      CLOUDFLARE_API_TOKEN | CLOUDFLARE_ACCOUNT_ID | CLOUDFLARE_ZONE_ID | LIVE_TEST_DOMAIN)
        [[ -n "${!key:-}" ]] && continue
        value="${value%$'\r'}"
        value="${value#\"}"; value="${value%\"}"
        value="${value#\'}"; value="${value%\'}"
        export "$key=$value"
        ;;
    esac
  done < <(grep -E '^[A-Z_]+=' .env)
fi
for key in "${keys[@]}"; do export "${key?}"; done

for tool in go docker; do
  command -v "$tool" >/dev/null || { echo "$tool is not installed" >&2; exit 1; }
done
docker compose version >/dev/null

mkdir -p work && chmod 700 work
case "${1:-run}" in
  run)
    PCT_LIVE_MODE=run go test -tags live -count=1 -v -timeout 30m -run '^TestLiveCloudflare$' .
    echo "What was created and removed: $(pwd)/work/report.json"
    ;;
  cleanup)
    PCT_LIVE_MODE=cleanup go test -tags live -count=1 -v -timeout 12m -run '^TestCleanupLeftovers$' .
    ;;
  *)
    echo "usage: $0 [run|cleanup]" >&2
    exit 2
    ;;
esac
