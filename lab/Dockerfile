# The one image every lab node runs. Binaries are not baked in: they are
# cross-compiled on the host into a run's directory and mounted read-only.
# Bases are pinned by digest (multi-platform indexes), so a rebuild gets
# the same Debian.
#
# The outside traffic-inspection tools (lab/dpi_test.go), built from their
# pinned sources. OpenGFW's repository is gone; the Go module proxy still
# serves its last release, and the checksum database vouches for it.
FROM golang:1.25-bookworm@sha256:3b4a11519ad929d1e1d261a12cff056f0c85b735253d7d861346b9c6f8b36437 AS dpi
RUN CGO_ENABLED=0 GOTOOLCHAIN=local go install -trimpath github.com/apernet/OpenGFW@v0.4.1
RUN apt-get update \
 && apt-get install -y --no-install-recommends autoconf automake libtool pkg-config gettext flex bison libpcap-dev
# nDPI 6.0
RUN git init -q /ndpi && cd /ndpi \
 && git fetch -q --depth 1 https://github.com/ntop/nDPI 1a5293396337f9a72dfee1fa070b2c4b0a0a3aaf \
 && git checkout -q FETCH_HEAD \
 && ./autogen.sh && ./configure && make -j4 && cp example/ndpiReader /go/bin/

FROM debian:bookworm-slim@sha256:7c7b2c966bc9ee8cedfeef67e0e279108992c77681fa595db4a9d65c06ccc587
# wireguard-tools: wg, to read handshakes and keys, and to run kernel
# WireGuard as the control the outside tools must catch; openssl and socat:
# TLS and TCP peers; nginx: the camouflage site, pinned, as its answers are
# what a prober compares ours with (Debian drops a pinned revision when it
# ships the next one: re-pin); netcat: raw TCP and UDP; dbus-daemon and
# systemd-resolved: a device whose OS resolves through resolved (started by
# the tests that need it, never by the image).
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      iproute2 nftables iputils-ping tcpdump curl ca-certificates procps \
      wireguard-tools openssl \
      nginx=1.22.1-9+deb12u12 netcat-openbsd socat \
      dbus-daemon systemd-resolved \
 && rm -rf /var/lib/apt/lists/*
# A server that the admin's app sets up over SSH, which has its time sync; ssh doesn't
# start in a node whose test doesn't ask for it.
RUN apt-get update \
 && apt-get install -y --no-install-recommends openssh-server openssh-client systemd-timesyncd \
 && systemctl disable ssh.service \
 && rm -rf /var/lib/apt/lists/*
# iperf3: the send queue's throughput cells (TP-302). Noninteractive: its
# package asks whether to run a daemon (no).
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends iperf3 \
 && rm -rf /var/lib/apt/lists/*
COPY --from=dpi /go/bin/OpenGFW /go/bin/ndpiReader /usr/bin/
# The real browser our traffic is compared with: Chrome for Testing's
# headless shell, pinned. A download that crawls goes on from another
# address of the host's.
ARG TARGETARCH
RUN case "$TARGETARCH" in \
      amd64) dir=linux64 sum=698e182d4e1144476a76e1453057a7cd8b4a5532270ff8813942df620b02a802 ;; \
      arm64) dir=linux-arm64 sum=c9133d3f2ab193c266b6b5611e65d30813c8168896e15d00440df4030757bd00 ;; \
      *) echo "no headless Chrome for $TARGETARCH" >&2; exit 1 ;; \
    esac \
 && for i in $(seq 40); do \
      curl -fsSL -C - -o /tmp/chrome.zip --connect-timeout 5 --speed-limit 300000 --speed-time 10 \
        "https://storage.googleapis.com/chrome-for-testing-public/159.0.8154.112/$dir/chrome-headless-shell-$dir.zip" && break; \
    done \
 && echo "$sum  /tmp/chrome.zip" | sha256sum -c - \
 && apt-get update && apt-get install -y --no-install-recommends unzip \
      libnss3 libnspr4 libglib2.0-0 libdbus-1-3 libexpat1 libatk1.0-0 libatk-bridge2.0-0 libatspi2.0-0 \
      libgbm1 libasound2 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxrandr2 libxkbcommon0 \
 && unzip -q /tmp/chrome.zip -d /usr/lib && mv "/usr/lib/chrome-headless-shell-$dir" /usr/lib/chrome \
 && ! ldd /usr/lib/chrome/chrome-headless-shell | grep 'not found' \
 && apt-get purge -y unzip && rm -rf /tmp/chrome.zip /var/lib/apt/lists/*
# The lab CA, made when the image is built and private to it, and the
# camouflage site's certificate it signs (lab.StartCamouflage): every node
# trusts the CA as a system root, so a reality listener's certificate
# check, and REALITY's own detection of the target's records, verify the
# lab's camouflage site as they would a real one.
RUN mkdir -p /etc/lab/ca /etc/lab/camouflage \
 && openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
      -subj "/CN=thinkpol lab CA" -keyout /etc/lab/ca/ca.key -out /etc/lab/ca/ca.crt 2>/dev/null \
 && printf 'subjectAltName=DNS:camouflage.example.net,DNS:www.example.net\nbasicConstraints=critical,CA:FALSE\nextendedKeyUsage=serverAuth\n' \
      > /etc/lab/camouflage/ext.cnf \
 && openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=camouflage.example.net" \
      -keyout /etc/lab/camouflage/key.pem -out /etc/lab/camouflage/req.pem 2>/dev/null \
 && openssl x509 -req -in /etc/lab/camouflage/req.pem -CA /etc/lab/ca/ca.crt -CAkey /etc/lab/ca/ca.key \
      -CAcreateserial -days 3650 -extfile /etc/lab/camouflage/ext.cnf -out /etc/lab/camouflage/cert.pem 2>/dev/null \
 && cp /etc/lab/ca/ca.crt /usr/local/share/ca-certificates/thinkpol-lab-ca.crt \
 && update-ca-certificates
# Stock Xray 26.3.27, which the reality package's dialer is checked against.
COPY --from=ghcr.io/xtls/xray-core:26.3.27@sha256:592ec4d11f656db95598d01e76dbcc6e002d67360b96a5436500a938230f52c7 /usr/local/bin/xray /usr/bin/xray
