# A server as it is right after its installation: systemd, SSH, sudo, curl, and one normal user, sam.
ARG BASE
FROM $BASE
ARG SUDO=NOPASSWD:
RUN if command -v apt-get >/dev/null; then \
      apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -qy --no-install-recommends systemd systemd-sysv dbus dbus-user-session libpam-systemd openssh-server sudo curl ca-certificates iproute2 iptables procps less && rm -rf /var/lib/apt/lists/*; \
      else dnf install -qy systemd openssh-server sudo curl ca-certificates iproute iptables-nft procps-ng less passwd util-linux && dnf clean all; fi \
  && useradd -m -s /bin/bash sam && echo sam:sam | chpasswd && echo "sam ALL=(ALL) $SUDO ALL" > /etc/sudoers.d/sam && chmod 440 /etc/sudoers.d/sam \
  && rm -f /run/nologin /etc/machine-id && touch /etc/machine-id && ssh-keygen -A \
  && (systemctl enable ssh 2>/dev/null || systemctl enable sshd) && systemctl mask systemd-resolved systemd-networkd systemd-firstboot getty.target console-getty.service 2>/dev/null; true
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
