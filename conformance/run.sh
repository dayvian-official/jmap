#!/usr/bin/env bash
# Runs the public JMAP test suite against examples/mail. It needs Go, Node.js
# 22 or later, git and npm. The push tests go through smee.io, a public relay,
# and only contain test data. They are skipped if it cannot be reached.
set -euo pipefail

cd "$(dirname "$0")/.."
port=${PORT:-8765}
suite=0f2c117dc5f3621bfa50cb0b8b4d4ac87a4154be
dir=$(mktemp -d)
server=
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$dir" || true' EXIT

git clone --quiet https://github.com/jmapio/jmap-test-suite "$dir/suite"
git -C "$dir/suite" checkout --quiet "$suite"
(cd "$dir/suite" && npm install --ignore-scripts --no-audit --no-fund --save-exact typescript@5.9.3 @types/node@22.19.9 >/dev/null && npm run --silent build)

go build -o "$dir/server.exe" ./examples/mail
"$dir/server.exe" -addr "localhost:$port" &
server=$!
for _ in $(seq 50); do
  curl --silent --output /dev/null "http://localhost:$port/.well-known/jmap" && break
  sleep 0.1
done

cat >"$dir/suite/config.json" <<EOF
{
  "sessionUrl": "http://localhost:$port/.well-known/jmap",
  "users": {
    "primary": {"username": "alice@example.com", "password": "demo"},
    "secondary": {"username": "bob@example.com", "password": "demo"}
  }
}
EOF
# The exit code also counts known differences, so check.mjs decides.
(cd "$dir/suite" && node dist/cli.js -c config.json --fail-only -o report.json) || [ $? -eq 1 ]
node conformance/check.mjs "$dir/suite/report.json"
