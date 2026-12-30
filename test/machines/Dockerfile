FROM debian:13
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -qy --no-install-recommends \
      systemd systemd-sysv dbus dbus-user-session libpam-systemd openssh-server sudo curl ca-certificates \
      iproute2 iptables procps less docker.io docker-cli docker-compose git gh \
  && docker compose version \
  && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash -G docker sam && echo 'sam ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/sam && chmod 440 /etc/sudoers.d/sam \
  && rm -f /run/nologin /etc/machine-id && touch /etc/machine-id && ssh-keygen -A \
  && systemctl enable ssh docker \
  && systemctl mask systemd-resolved systemd-networkd systemd-firstboot getty.target console-getty.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
