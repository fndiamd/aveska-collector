# Ubuntu 24.04 with systemd as PID 1 and OpenSSH, like a fresh VPS.
# Used only by test/integration/run.sh; never run the installer on a laptop.
FROM ubuntu:24.04

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv openssh-server dbus nginx procps ca-certificates curl \
 && rm -rf /var/lib/apt/lists/* \
 && ssh-keygen -A \
 && systemctl enable ssh nginx \
 && systemctl mask getty.target console-getty.service

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
