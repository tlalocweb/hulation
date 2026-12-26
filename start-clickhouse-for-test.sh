#!/bin/bash
set -euo pipefail

case "$*" in
    '')
        mkdir -p ./test_ch_data ./test_ch_logs
        port_binding_prefix=
        storage=(
            -v "$(realpath ./test_ch_data):/var/lib/clickhouse"
            -v "$(realpath ./test_ch_logs):/var/log/clickhouse-server"
        )
        ;;
    --ephemeral)
        port_binding_prefix=127.0.0.1:
        storage=(-v /var/lib/clickhouse -v /var/log/clickhouse-server)
        ;;
    *)
        printf 'Usage: %s [--ephemeral]\n' "$0" >&2
        exit 2
        ;;
esac

# Mount a users.d override so the default user accepts connections from
# the docker bridge (host → container hop). Recent CH images ship a
# default-user.xml that limits default to ::1/127.0.0.1, which fails
# auth for any TCP connection from outside the container.
docker run -d \
    -p "${port_binding_prefix}9010:9000" -p "${port_binding_prefix}8133:8123" \
    --cap-add=SYS_NICE --cap-add=NET_ADMIN --cap-add=IPC_LOCK \
    "${storage[@]}" \
    -v "$(realpath ./test/clickhouse-config/users.d):/etc/clickhouse-server/users.d:ro" \
    --name "${HULA_CLICKHOUSE_TEST_CONTAINER:-hulation-test-clickhouse}" \
    --ulimit nofile=262144:262144 clickhouse/clickhouse-server:26.4
