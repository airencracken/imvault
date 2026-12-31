#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
# Pull the pinned Debian image and print its full name. A registry refuses when
# a shared runner address asks too often, so ask the next one. All three serve
# the same official image, and Docker checks it against the digest.

digest=sha256:a29215f6a35e51e22adffa17f89e9d2ef06214e64a2bad10d765c46aea49f11f
for wait in 0 30 180; do
	sleep "${DEBIAN_IMAGE_WAIT:-$wait}"
	for registry in public.ecr.aws/docker/library mirror.gcr.io/library docker.io/library; do
		image="$registry/debian:trixie-slim@$digest"
		if docker pull -q "$image" >&2; then
			printf '%s\n' "$image"
			exit 0
		fi
	done
done
echo "No registry would serve the Debian image." >&2
exit 1
