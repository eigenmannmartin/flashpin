#!/usr/bin/env bash
# Initial Quobyte Cluster Setup
set -euo pipefail
: "${QUOBYTE_API:?}" "${QUOBYTE_DEVICES:?}"


for dev in $QUOBYTE_DEVICES; do
  IFS=: read -r path type _ <<<"$dev"
  [[ -f $path/QUOBYTE_DEV_SETUP ]] || qmkdev -d -t "$type" "$path"
done

rpc() {
  curl -sS --retry 60 --retry-delay 5 --retry-all-errors -u admin:quobyte -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\": \"2.0\", \"id\": 1, \"method\": \"$1\", \"params\": $2}" "$QUOBYTE_API"
}
if ! rpc getUsers '{}' | grep -q user_name; then
  rpc acceptTermsAndConditions '{"version_of_terms_and_conditions": "August 14, 2020"}' >/dev/null
  rpc createUser '{"user_name": "admin", "password": "quobyte", "role": "SUPER_USER", "member_of_group": ["admin"]}' >/dev/null
fi
# The operator's own user. A super user, as the free license allows no other roles.
if ! rpc getUsers '{}' | grep -q '"flashpin"'; then
  rpc createUser '{"user_name": "flashpin", "password": "flashpin-e2e", "role": "SUPER_USER", "member_of_group": ["admin"]}' >/dev/null
fi
qmgmt user login admin quobyte
# e2e access key, skipped if it exists.
qmgmt -y accesskey import /dev/stdin <<'CSV'
MANAGEMENT_ACCESS_KEY
flashpin,flashpine2eoperator1,flashpine2eoperatorsecret0123456789abcde
CSV

set_tag() {
  local path=$1 want=$2 id tags
  until read -r id tags < <(qmgmt device list --list-columns current_mount_path,device_id,device_tags |
    awk -v p="$path" '$1 == p { print $2, $3 }') && [[ $id ]]; do
    echo "waiting for $path to register"
    sleep 5
  done
  if [[ $tags != "$want" ]]; then
    qmgmt -y device update remove-tags "$id" "$tags"
    qmgmt -y device update add-tags "$id" "$want"
  fi
}
for dev in $QUOBYTE_DEVICES; do
  IFS=: read -r path _ tag <<<"$dev"
  [[ -z $tag ]] || set_tag "$path" "$tag"
done

# The clock is the host's; Quobyte's containers have no chronyc/ntpstat to report it.
qmgmt -y rules import --format json server/no_ntp_detected <<<'{"rule_identifier": "server/no_ntp_detected", "enabled": false, "alert_after_seconds": 60}'
qmgmt -y policy-rule import --clear --format proto "$(dirname "$0")/rules.txtpb"

touch /tmp/ready
exec sleep infinity
