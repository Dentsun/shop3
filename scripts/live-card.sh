#!/usr/bin/env bash
# Prints one funded test card for the live acquirer checks, as PAN:YYMM (ADR 0034): signs up a throwaway customer on a
# running Drizzle stack, issues a card and funds it. Use it as
#   export SHOP3_LIVE_CARD=$(bash scripts/live-card.sh)
# Needs the drizzlectl binary (DRIZZLECTL, default: drizzlectl on PATH). DRIZZLE_ACCOUNTS_URL and DRIZZLE_LEDGER_TARGET point it at a stack that
# is not on the default ports. The card number is a test number and the password is thrown away; only the card is printed.
set -eu -o pipefail

ctl=${DRIZZLECTL:-drizzlectl}
tag="$(date +%s)-$(openssl rand -hex 4)"
email="shop3-live-$tag@example.test"
password="$(openssl rand -hex 16)"

field() { awk -v k="$1" '$1 == k { print $2 }'; }

account=$("$ctl" signup --email "$email" --password "$password" | field account_id)
"$ctl" login --email "$email" --password "$password" > /dev/null
card=$("$ctl" card issue --account "$account")
"$ctl" fund --account "$account" --amount 1000.00 --key "shop3-live-$tag" > /dev/null
echo "$(field number <<< "$card"):$(field expiry <<< "$card")"
