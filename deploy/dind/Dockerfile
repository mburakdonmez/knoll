# Docker Engine + gVisor (runsc) for the all-in-one stack. Needs privileged: true.
# Socket only: /run/knoll-docker/docker.sock, group "docker" (gid 2375 in the base image).

# Pinned by the digest of its multi-arch index; Dependabot updates it. DOCKER_VERSION comes from the base image.
FROM docker:29-dind@sha256:13e787938caa6db4659ffe840640dddf1c406e2cff139d315df75c3407345ca5

# Change the release and the three hashes together (published gvisor.tar.bz2.sha512 values, and the
# SHA-256 of the LICENSE file of gVisor at the git tag release-<release>).
ARG GVISOR_RELEASE=20261019.0
ARG GVISOR_SHA512_AMD64=7cbc2aeeee809dcccfb40e612504a1b76f2c119790cee59e482f7b35428cccc4f71705e7e322442d07d1f7d29b5d9e72e31319fc3088d6dcbec9fc7c1f0d8881
ARG GVISOR_SHA512_ARM64=6b14b582cd3185169df54275eed8721d94c9b40e6cb1533d0d0c46573271c6d2d03db586ea1caac46a45e805797f00b115bead9fb93636a1ffa69f2430958977
ARG GVISOR_LICENSE_SHA256=0fbab5c58efbdf6d31e8085214f2dd821659c03d73cff3ed2b08e98826ea1cd9
ARG TARGETARCH

RUN set -eux; \
	case "${TARGETARCH:-$(uname -m)}" in \
		amd64|x86_64) arch=x86_64; sum="${GVISOR_SHA512_AMD64}" ;; \
		arm64|aarch64) arch=aarch64; sum="${GVISOR_SHA512_ARM64}" ;; \
		*) echo "gVisor has no build for ${TARGETARCH}" >&2; exit 1 ;; \
	esac; \
	url="https://storage.googleapis.com/gvisor/releases/release/${GVISOR_RELEASE}/${arch}/gvisor.tar.bz2"; \
	wget -q -O /tmp/gvisor.tar.bz2 "$url"; \
	echo "${sum}  /tmp/gvisor.tar.bz2" | sha512sum -c -; \
	tar -xjf /tmp/gvisor.tar.bz2 --no-same-owner -C /usr/local/bin runsc containerd-shim-runsc-v1 gvisor-bin; \
	rm /tmp/gvisor.tar.bz2; \
	mkdir -p /usr/share/doc/gvisor; \
	wget -q -O /usr/share/doc/gvisor/LICENSE "https://raw.githubusercontent.com/google/gvisor/release-${GVISOR_RELEASE}/LICENSE"; \
	echo "${GVISOR_LICENSE_SHA256}  /usr/share/doc/gvisor/LICENSE" | sha256sum -c -; \
	printf '%s\n' \
		"runsc, containerd-shim-runsc-v1 and gvisor-bin in /usr/local/bin are gVisor release ${GVISOR_RELEASE}," \
		"from https://github.com/google/gvisor (Apache License 2.0, see LICENSE)." \
		"Source: https://github.com/google/gvisor/tree/release-${GVISOR_RELEASE}" \
		>/usr/share/doc/gvisor/README; \
	chmod -R a+rX,go-w /usr/share/doc/gvisor; \
	chmod -R a+rX,go-w /usr/local/bin/runsc /usr/local/bin/containerd-shim-runsc-v1 /usr/local/bin/gvisor-bin; \
	runsc --version; \
	test "$(getent group docker | cut -d: -f3)" = 2375; \
	mkdir -p /etc/docker /run/knoll-docker

COPY daemon.json /etc/docker/daemon.json
COPY docker-notices /usr/share/doc/docker/NOTICE
COPY knoll-sources /usr/local/sbin/knoll-sources
# The Docker programs of the base image come without their license files.
RUN set -eu; \
	cp /usr/share/doc/gvisor/LICENSE /usr/share/doc/docker/LICENSE; \
	{ \
		echo "Docker programs of the base image docker:${DOCKER_VERSION}-dind, Apache License 2.0 (see LICENSE and NOTICE):"; \
		echo "- $(dockerd --version): https://github.com/moby/moby and https://github.com/docker/cli"; \
		echo "- containerd $(ctr --version | awk '{print $3}'): https://github.com/containerd/containerd"; \
		echo "- $(runc --version | head -n 1): https://github.com/opencontainers/runc"; \
		echo "- $(docker buildx version | awk '{print "buildx " $2}'): https://github.com/docker/buildx"; \
		echo "- $(docker compose version): https://github.com/docker/compose"; \
		echo "- docker-init: $(docker-init --version) (MIT): https://github.com/krallin/tini"; \
		echo "The source code of a version is at the tag of that version, for example https://github.com/moby/moby/tree/docker-v<version>."; \
	} >/usr/share/doc/docker/README; \
	chmod -R a+rX,go-w /usr/share/doc/docker; \
	chmod 0755 /usr/local/sbin/knoll-sources; \
	knoll-sources

ENV DOCKER_HOST=unix:///run/knoll-docker/docker.sock
VOLUME /var/lib/docker

HEALTHCHECK --interval=5s --timeout=5s --start-period=60s --retries=12 \
	CMD docker info --format '{{.ServerVersion}}' >/dev/null || exit 1

# The base entrypoint wraps "dockerd" with the dind cgroup setup. No TCP listener.
CMD ["dockerd", "--host=unix:///run/knoll-docker/docker.sock", "--group=docker"]
