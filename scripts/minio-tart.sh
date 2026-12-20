#!/bin/sh
# Run MinIO in a Tart Ubuntu VM for the live S3 tests, reachable on
# http://127.0.0.1:9000 through an ssh tunnel.
#
#   scripts/minio-tart.sh up     # clone, boot, build and start MinIO, open the tunnel
#   TEST_S3_ENDPOINT=http://127.0.0.1:9000 TEST_S3_ACCESS_KEY=poikiletest \
#     TEST_S3_SECRET_KEY=poikiletest-secret go test ./store/s3/ -count=1 -v
#   scripts/minio-tart.sh down   # close the tunnel, stop and delete the VM
#
# MinIO no longer publishes free binaries, so it is built from source for
# linux/arm64 here and copied into the VM. The tunnel is needed because
# macOS Local Network privacy blocks a freshly built test binary from
# reaching the VM's address directly ("no route to host").
set -eu

VM=${POIKILE_MINIO_VM:-poikile-minio}
IMAGE=ghcr.io/cirruslabs/ubuntu:24.04
WORK=${TMPDIR:-/tmp}/poikile-minio
USER_=poikiletest
PASS=poikiletest-secret
SSH_OPTS="-i $WORK/key -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"

up() {
	mkdir -p "$WORK"
	bin="$WORK/gopath/bin/linux_arm64/minio"
	if [ ! -x "$bin" ]; then
		echo "building minio for linux/arm64"
		GOOS=linux GOARCH=arm64 CGO_ENABLED=0 GOPATH="$WORK/gopath" \
			GOMODCACHE="$(go env GOMODCACHE)" go install github.com/minio/minio@latest \
			>"$WORK/build.log" 2>&1 || { cat "$WORK/build.log" >&2; exit 1; }
	fi
	tart list -q | grep -qx "$VM" || tart clone "$IMAGE" "$VM"
	if [ "$(tart list --format json | python3 -c "import json,sys; print(next((v['State'] for v in json.load(sys.stdin) if v['Name']=='$VM'), ''))")" != running ]; then
		nohup tart run --no-graphics "$VM" >"$WORK/tart.log" 2>&1 &
	fi
	ip=$(tart ip "$VM" --wait 120)
	until tart exec "$VM" true 2>/dev/null; do sleep 2; done
	tart exec -i "$VM" sh -c 'cat > /tmp/minio && chmod +x /tmp/minio' <"$bin"
	tart exec "$VM" sh -c "pkill -x minio || true; MINIO_ROOT_USER=$USER_ MINIO_ROOT_PASSWORD=$PASS setsid nohup /tmp/minio server /tmp/data --address :9000 >/tmp/minio.log 2>&1 &"
	[ -f "$WORK/key" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
	tart exec -i "$VM" sh -c 'mkdir -p ~/.ssh && cat >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys' <"$WORK/key.pub"
	# shellcheck disable=SC2086
	ssh $SSH_OPTS -o ExitOnForwardFailure=yes -fN -L 127.0.0.1:9000:127.0.0.1:9000 "admin@$ip"
	until curl -fs -o /dev/null http://127.0.0.1:9000/minio/health/live; do sleep 1; done
	echo "minio ready at http://127.0.0.1:9000 ($USER_ / $PASS)"
}

down() {
	pkill -f "ssh .*-L 127.0.0.1:9000:127.0.0.1:9000" || true
	tart stop "$VM" 2>/dev/null || true
	tart delete "$VM" 2>/dev/null || true
}

case "${1:-}" in
up) up ;;
down) down ;;
*) echo "usage: $0 up|down" >&2; exit 2 ;;
esac
