# Knoll desktop den: XFCE seen through TigerVNC on port 5900.
# Contract: docs/ARCHITECTURE.md, "Den images". Built by the runner with the
# classic builder, so no BuildKit-only syntax here.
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
#
# Firefox ESR comes from Mozilla's apt repository (the Ubuntu package is a snap
# shim that does not work in containers).
RUN printf '%s\n' 'path-exclude=/usr/share/doc/*' 'path-include=/usr/share/doc/*/copyright' 'path-exclude=/usr/share/info/*' \
      > /etc/dpkg/dpkg.cfg.d/knoll-docs \
 && apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl gnupg \
 && install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL https://packages.mozilla.org/apt/repo-signing-key.gpg -o /etc/apt/keyrings/packages.mozilla.org.asc \
 && echo "deb [signed-by=/etc/apt/keyrings/packages.mozilla.org.asc] https://packages.mozilla.org/apt mozilla main" > /etc/apt/sources.list.d/mozilla.list \
 && printf 'Package: *\nPin: origin packages.mozilla.org\nPin-Priority: 1000\n' > /etc/apt/preferences.d/mozilla \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      tini sudo bash less nano git python3 procps psmisc iproute2 iputils-ping unzip xz-utils \
      dbus dbus-x11 dbus-user-session at-spi2-core libatk-adaptor libgail-common \
      tigervnc-standalone-server tigervnc-tools x11-xserver-utils xauth \
      xfce4-session xfwm4 xfce4-panel xfdesktop4 xfce4-settings xfce4-terminal xfconf thunar \
      xfce4-notifyd exo-utils elementary-xfce-icon-theme gnome-themes-extra \
      xdotool scrot xclip xsel ffmpeg \
      fonts-dejavu-core fonts-liberation fonts-noto-color-emoji \
      firefox-esr \
 && apt-get purge -y gnupg \
 && apt-get autoremove -y \
 && find /usr/share/doc -mindepth 2 ! -type d ! -name copyright -delete \
 && find /usr/share/doc -mindepth 1 -type d -empty -delete \
 && rm -rf /var/lib/apt/lists/* /var/cache/apt/* /usr/share/man/* /usr/share/info/*

# The base image ships user "ubuntu" with uid 1000. Knoll wants "knoll" there.
RUN userdel -r ubuntu 2>/dev/null || true \
 && useradd -m -u 1000 -U -s /bin/bash -G sudo knoll \
 && echo 'knoll ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/knoll \
 && chmod 0440 /etc/sudoers.d/knoll \
 && mkdir -p /run/dbus /tmp/.X11-unix \
 && chmod 1777 /tmp/.X11-unix

COPY skel/ /home/knoll/
COPY knoll-desktop-init /usr/local/bin/knoll-desktop-init
COPY firefox-policies.json /etc/firefox/policies/policies.json
# The firefox-esr package of Mozilla has no copyright file.
COPY firefox-copyright /usr/share/doc/firefox-esr/copyright
# /usr/share/doc/knoll-sources.txt: the source of each package, and the written offer for it.
COPY knoll-sources /usr/local/sbin/knoll-sources
RUN chmod 0755 /usr/local/bin/knoll-desktop-init /usr/local/sbin/knoll-sources \
 && knoll-sources \
 && cp /etc/xdg/xfce4/panel/default.xml /etc/xdg/xfce4/xfconf/xfce-perchannel-xml/xfce4-panel.xml \
 && chown -R knoll:knoll /home/knoll \
 && ln -sf /usr/bin/firefox-esr /usr/local/bin/firefox \
 && update-alternatives --install /usr/bin/x-www-browser x-www-browser /usr/bin/firefox-esr 100

# Firefox runs with its security sandbox on. Do not set MOZ_DISABLE_*_SANDBOX:
# Firefox then shows "The security sandbox is disabled" on each start.
# Measured with Firefox ESR 153 (2026-11):
# - runsc (gVisor): seccomp-bpf, TSYNC and user namespaces work. Each child
#   process gets its own filter and user namespace (and network namespace,
#   except the socket process).
# - runc: seccomp-bpf and TSYNC work. The default Docker seccomp profile
#   blocks unshare(CLONE_NEWUSER), so Firefox runs without the namespace
#   layer and shows no warning. Do not loosen the container for it.
ENV DISPLAY=:1 \
    KNOLL_DISPLAY=1280x800 \
    NO_AT_BRIDGE=0 \
    GTK_MODULES=gail:atk-bridge \
    ACCESSIBILITY_ENABLED=1

LABEL knoll.managed=true knoll.image=desktop \
      org.opencontainers.image.source=https://github.com/mburakdonmez/knoll \
      org.opencontainers.image.licenses=Apache-2.0
EXPOSE 5900
WORKDIR /home/knoll
ENTRYPOINT ["/usr/bin/tini", "-g", "--", "/usr/local/bin/knoll-desktop-init"]
