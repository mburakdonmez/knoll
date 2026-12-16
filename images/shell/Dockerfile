# Knoll shell den: no display, idles under tini so exec and terminals work.
# Contract: docs/ARCHITECTURE.md, "Den images".
FROM ubuntu:24.04@sha256:b70dd3c4c01054b2d52f59986b17a9b070612a0a8eee1bc8a8dde885bd120e18

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8 \
    TZ=Etc/UTC

# Keep the license file of each package, /usr/share/doc/<package>/copyright, and
# drop the other docs. The dpkg filter of ubuntu:24.04 (dpkg.cfg.d/excludes)
# keeps the copyright files and the changelogs. This one comes after it, so it
# also drops the changelogs and the info pages, for apt-get in a den too.
# find removes the docs that the base image ships outside of dpkg's filter.
RUN printf '%s\n' 'path-exclude=/usr/share/doc/*' 'path-include=/usr/share/doc/*/copyright' 'path-exclude=/usr/share/info/*' \
      > /etc/dpkg/dpkg.cfg.d/knoll-docs \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      tini bash ca-certificates curl git python3 sudo less nano procps iproute2 unzip xz-utils \
 && find /usr/share/doc -mindepth 2 ! -type d ! -name copyright -delete \
 && find /usr/share/doc -mindepth 1 -type d -empty -delete \
 && rm -rf /var/lib/apt/lists/* /var/cache/apt/* /usr/share/man/* /usr/share/info/*

# /usr/share/doc/knoll-sources.txt: the source of each package, and the written offer for it.
COPY knoll-sources /usr/local/sbin/knoll-sources
RUN chmod 0755 /usr/local/sbin/knoll-sources && knoll-sources

# The base image ships user "ubuntu" with uid 1000. Knoll wants "knoll" there.
RUN userdel -r ubuntu 2>/dev/null || true \
 && useradd -m -u 1000 -U -s /bin/bash -G sudo knoll \
 && echo 'knoll ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/knoll \
 && chmod 0440 /etc/sudoers.d/knoll

LABEL knoll.managed=true knoll.image=shell \
      org.opencontainers.image.source=https://github.com/mburakdonmez/knoll \
      org.opencontainers.image.licenses=Apache-2.0
WORKDIR /home/knoll
ENTRYPOINT ["/usr/bin/tini", "-g", "--"]
CMD ["sleep", "infinity"]
