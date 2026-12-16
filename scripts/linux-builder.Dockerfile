# Build image for scripts/package-linux.sh. Ubuntu 22.04 keeps the AppImage on glibc 2.35.
FROM ubuntu:22.04
ARG GO_VERSION
RUN apt-get update \
	&& DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
		build-essential pkg-config file ca-certificates curl libgtk-3-dev libwebkit2gtk-4.1-dev \
	&& rm -rf /var/lib/apt/lists/*
RUN curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-$(dpkg --print-architecture).tar.gz" | tar -xz -C /usr/local
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local GOFLAGS=-buildvcs=false APPIMAGE_EXTRACT_AND_RUN=1
