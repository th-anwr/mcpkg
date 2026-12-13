#!/usr/bin/env bash
# CloudShell's public IP can change between sessions. Run this if SSH times out.
set -euo pipefail
# shellcheck source=deploy/aws/lib.sh
. "$(dirname "$0")/lib.sh"
# A plain assignment, so set -e stops here when ensure_sg fails.
SG_ID=$(ensure_sg)
allow_ssh_from_me "$SG_ID"
