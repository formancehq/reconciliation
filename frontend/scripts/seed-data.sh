#!/usr/bin/env bash
# Seed the demo DATA ledger that the reconciliation demo rules run against.
#
# Reconciliation writes only its own control ledger; the business data it reads
# lives on other ledgers. This script builds a small, self-contained `mortgage`
# loan book on a local Ledger v3, whose balances produce the exact PASS/FAIL mix
# the rules in seed-demo.mjs expect.
#
# Run this FIRST, then `node scripts/seed-demo.mjs` to create the rules,
# evaluate them, and drive the alert lifecycle.
#
# Idempotent by convergence: balances are moved TO a target rather than minted
# as a fixed delta, so re-running settles the same book whatever the ledger held
# before. That matters because the demo verdicts are absolute amounts — a book
# minted twice would put the company tranche at 6M against its 5M floor, turning
# an expected FAIL into a legitimate PASS.
#
# Env:
#   LEDGER      data ledger name              (default: mortgage)
#   ASSET       asset code                    (default: USD/2)
#   SERVER      ledger gRPC address           (default: 127.0.0.1:8888)
#   LEDGERCTL   path to the ledgerctl binary  (default: the sibling ledger repo build)
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LEDGER="${LEDGER:-mortgage}"
ASSET="${ASSET:-USD/2}"
SERVER="${SERVER:-127.0.0.1:8888}"
# Default to the ledgerctl built in the sibling ledger checkout (../../../ledger).
LEDGERCTL="${LEDGERCTL:-$(cd "$DIR/../../.." 2>/dev/null && pwd)/ledger/build/ledgerctl}"

if [[ ! -x "$LEDGERCTL" ]]; then
  echo "✗ ledgerctl not found at: $LEDGERCTL" >&2
  echo "  Build it (cd <ledger repo> && go build -o build/ledgerctl ./cmd/ledgerctl)" >&2
  echo "  or set LEDGERCTL=/path/to/ledgerctl" >&2
  exit 1
fi

lc() { "$LEDGERCTL" --insecure --server "$SERVER" "$@"; }

# balance <address> — the account's current balance for $ASSET, 0 when the
# account or the asset is absent. Parsed from ledgerctl's --json with awk so the
# script keeps its only dependencies as ledgerctl and a POSIX shell. The `|| true`
# matters under `set -euo pipefail`: an absent account makes ledgerctl exit
# non-zero, and that must read as "holds nothing", not abort the seed.
balance() {
  local out
  out=$( { lc accounts show "$1" --ledger "$LEDGER" --json 2>/dev/null || true; } | awk -v want="$ASSET" '
    /"asset"/   { a = $0; sub(/.*"asset": "/, "", a); sub(/".*/, "", a) }
    /"balance"/ { if (a == want) { b = $0; sub(/.*"balance": "/, "", b); sub(/".*/, "", b); print b; exit } }
  ' || true)
  printf '%s' "${out:-0}"
}

# at <address> <target> — move the account to exactly <target>, minting the
# shortfall from world or burning the excess back to it. Converging rather than
# minting a delta is what makes a re-run safe on a ledger that has already been
# seeded (see the header).
at() {
  local address="$1" target="$2" cur delta posting out
  cur=$(balance "$address")
  delta=$(( target - cur ))
  if (( delta == 0 )); then
    echo "  · $address already at $target"
    return
  fi
  if (( delta > 0 )); then
    posting="world,$address,$delta,$ASSET"
  else
    posting="$address,world,$(( -delta )),$ASSET"
  fi
  if out=$(lc transactions create --ledger "$LEDGER" --posting "$posting" 2>&1); then
    echo "  + $address $cur → $target"
  else
    echo "  ✗ $address → $target" >&2; printf '    %s\n' "$out" >&2; return 1
  fi
}

echo "Seeding data ledger \"$LEDGER\" (asset \"$ASSET\") on $SERVER"
if ! out=$(lc ledgers create "$LEDGER" 2>&1) && [[ "$out" != *"already exists"* ]]; then
  echo "✗ ledger \"$LEDGER\" could not be created" >&2; printf '    %s\n' "$out" >&2; exit 1
fi

# Loan 201 book — balances chosen to make each demo rule land on a known verdict:
at loan:201:principal         25000000   # >20M cap => exposure FAIL; >=0 => floor PASS
at loan:201:company:tranche-a  3000000   # <5M floor => company-floor FAIL
at loan:201:investor:fund-x   22000000   # != company 3M => parity FAIL
at loan:201:repaid:2026-q1     5000000   # != principal 25M (tol 100) => FAIL
at loan:201:interest:accrued          0  # accrued then cleared => interest:* nets to 0 => PASS

echo
echo "✓ Data ledger seeded. Now create the rules:"
echo "    RECON_API_URL=http://localhost:8081 LEDGER=$LEDGER ASSET=$ASSET node $DIR/seed-demo.mjs"
