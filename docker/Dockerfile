# syntax=docker/dockerfile:1

# --- build stage -----------------------------------------------------------
# Only this stage needs the Rust toolchain, the crate cache and the source.
# None of it survives into the shipped image.
#
# rust:alpine builds for the musl target, so the result is one statically
# linked binary with no libc to match. musl-dev is the C library's headers and
# start files; cmake and make are for the C code in rustls's crypto provider
# (aws-lc-sys). The image already has the C compiler.
FROM rust:1-alpine AS builder

RUN apk add --no-cache musl-dev cmake make

WORKDIR /build

# The dependency layer. Only the manifests are copied, over empty sources, so
# Docker caches the download and compile of every crate until Cargo.toml or
# Cargo.lock changes: an edit to the Rust source re-runs only the build below.
# `macros`, `wire` and `client` are workspace members, so their manifests are
# needed here too.
#
# --jobs 4, here and below, leaves the rest of the server's 8 cores to what runs
# on it. rustc's own threads count towards it, so it holds for one crate too.
COPY Cargo.toml Cargo.lock ./
COPY macros/Cargo.toml macros/Cargo.toml
COPY wire/Cargo.toml wire/Cargo.toml
COPY client/Cargo.toml client/Cargo.toml
RUN mkdir -p src macros/src wire/src client/src \
 && echo 'fn main() {}' | tee src/main.rs > client/src/main.rs \
 && : > macros/src/lib.rs \
 && : > wire/src/lib.rs \
 && cargo build --release --features container --jobs 4 \
 && rm -rf src macros/src wire/src client/src

# The real sources, and what is compiled into the binary: static/ (the
# frontend) and config/ (defaults.yaml, language.yaml, example_header.yaml,
# api.* and mcp.*). .dockerignore keeps config.yaml and secret.key out of the
# context, so they cannot be embedded.
COPY . .

# COPY keeps each file's own modification time, which can be older than the
# empty sources above; cargo would then think the crates are unchanged.
RUN touch src/main.rs macros/src/lib.rs wire/src/lib.rs

# One binary. The frontend is compiled into it, and account administration is
# the "manage" subcommand, so the image needs no static directory, no
# language.yaml and no second executable.
#
# --features container pins the image's fixed layout into the binary: config at
# /app/config/config.yaml with secret.key beside it, state in /app/data, the
# control socket on the tmpfs at /tmp, listening on 0.0.0.0. That is what
# replaces setting them through ENV, and why `docker exec <name> /app/server
# manage ...` needs nothing extra. The program itself reads no environment.
RUN cargo build --release --features container --jobs 4 \
 && install -D target/release/server /out/server

# --- the client ------------------------------------------------------------
# The program for linked computers (client/), for every system one can have.
# Zig is the linker for all of them, so no SDK of Apple or Microsoft is needed.
# Only what the client is made of is copied, so a change to the server does not
# build it again, and the clients out there do not update for nothing.
FROM rust:1-alpine AS client-builder
RUN apk add --no-cache musl-dev zig \
 && cargo install --locked --jobs 4 cargo-zigbuild \
 && rustup target add aarch64-apple-darwin x86_64-apple-darwin x86_64-pc-windows-gnu \
      x86_64-unknown-linux-musl aarch64-unknown-linux-musl
WORKDIR /build
COPY Cargo.toml Cargo.lock ./
COPY macros/Cargo.toml macros/Cargo.toml
COPY wire/Cargo.toml wire/Cargo.toml
COPY client/Cargo.toml client/Cargo.toml
RUN mkdir -p src macros/src wire/src client/src \
 && echo 'fn main() {}' | tee src/main.rs > client/src/main.rs \
 && : > macros/src/lib.rs \
 && : > wire/src/lib.rs \
 && for target in aarch64-apple-darwin x86_64-apple-darwin x86_64-pc-windows-gnu \
      x86_64-unknown-linux-musl aarch64-unknown-linux-musl; do \
      cargo zigbuild --release --jobs 4 -p restic-client --target "$target" || exit 1; \
    done
COPY wire wire
COPY client client
RUN touch wire/src/lib.rs client/src/main.rs \
 && mkdir /out \
 && while read -r target name; do \
      cargo zigbuild --release --jobs 4 -p restic-client --target "$target" </dev/null || exit 1; \
      case "$name" in *.exe) end=.exe ;; *) end= ;; esac; \
      cp "target/$target/release/restic-client$end" "/out/$name" || exit 1; \
    done <<'LIST'
aarch64-apple-darwin restic-client-macos-arm64
x86_64-apple-darwin restic-client-macos-intel
x86_64-pc-windows-gnu restic-client-windows.exe
x86_64-unknown-linux-musl restic-client-linux
aarch64-unknown-linux-musl restic-client-linux-arm64
LIST

# The restic each client runs: the same release as below, checked the same way.
# gzip -n leaves the time out, so the same release is always the same file.
FROM alpine:3.24 AS client-restic
ARG RESTIC_VERSION=0.18.1
RUN mkdir /out && cd /tmp \
 && while read -r system file sum; do \
      wget -q -O archive "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_${file}" || exit 1; \
      echo "${sum}  archive" | sha256sum -c - || exit 1; \
      case "$file" in *.zip) unzip -p archive ;; *) bunzip2 -c < archive ;; esac > restic || exit 1; \
      gzip -n -9 < restic > "/out/restic-${system}.gz" || exit 1; \
    done <<'LIST'
macos-arm64 darwin_arm64.bz2 193fccc8bb4567b498923bc70261e104ff22be88016f0f108b035dad372ab711
macos-intel darwin_amd64.bz2 eb8543ed92ff1ddb67762daebf09f7bea4b0c37d21edb6a910bee3d4f514015f
windows windows_amd64.zip 0c1a713440578cb400d2e76208feb24f1b339426b075a21f73b6b2132692515d
linux linux_amd64.bz2 680838f19d67151adba227e1570cdd8af12c19cf1735783ed1ba928bc41f363d
linux-arm64 linux_arm64.bz2 87f53fddde38764095e9c058a3b31834052c37e5826d2acf34e18923c006bd45
LIST

# What the server hands out. scripts/build_client.sh takes it from here too.
FROM scratch AS clients
COPY --from=client-builder /out /
COPY --from=client-restic /out /

# --- restic ----------------------------------------------------------------
# The program that downloads and previews come from: restic's own release at a
# pinned version, checked against the SHA-256 sums published with it. To
# upgrade, change the version and the sums here and in client-restic above
# (SHA256SUMS on the release page).
FROM alpine:3.24 AS restic
ARG TARGETARCH
ARG RESTIC_VERSION=0.18.1
RUN case "${TARGETARCH:-$( apk --print-arch )}" in \
      amd64|x86_64)  arch=amd64 sum=680838f19d67151adba227e1570cdd8af12c19cf1735783ed1ba928bc41f363d ;; \
      arm64|aarch64) arch=arm64 sum=87f53fddde38764095e9c058a3b31834052c37e5826d2acf34e18923c006bd45 ;; \
      *) echo "no restic checksum for this processor" >&2; exit 1 ;; \
    esac \
 && wget -q -O /restic.bz2 "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_linux_${arch}.bz2" \
 && echo "${sum}  /restic.bz2" | sha256sum -c - \
 && bunzip2 /restic.bz2 \
 && chmod 0755 /restic

# --- rclone ----------------------------------------------------------------
# What reaches Samba shares and clouds: rclone's own release at a pinned
# version, checked against the sums published with it. To upgrade, change the
# version and the sums here (https://downloads.rclone.org/v<version>/SHA256SUMS).
FROM alpine:3.24 AS rclone
ARG TARGETARCH
ARG RCLONE_VERSION=1.76.1
RUN case "${TARGETARCH:-$( apk --print-arch )}" in \
      amd64|x86_64)  arch=amd64 sum=76e009a1d5d9325eeec3f9e0f6140c48f7b06a8cc66cec4d8ce8f1024ffa6c31 ;; \
      arm64|aarch64) arch=arm64 sum=3eef4b7ed3f71f9d8c37ab63939caafb35f61441819bb91c53b4ce5c1181c698 ;; \
      *) echo "no rclone checksum for this processor" >&2; exit 1 ;; \
    esac \
 && wget -q -O /rclone.zip "https://downloads.rclone.org/v${RCLONE_VERSION}/rclone-v${RCLONE_VERSION}-linux-${arch}.zip" \
 && echo "${sum}  /rclone.zip" | sha256sum -c - \
 && unzip -p /rclone.zip "rclone-v${RCLONE_VERSION}-linux-${arch}/rclone" > /rclone \
 && chmod 0755 /rclone

# --- runtime stage ---------------------------------------------------------
FROM alpine:3.24 AS runtime

# ca-certificates is the only package added: without it any outbound HTTPS
# this app makes (webhooks) fails with an opaque certificate error.
#
# The uid/gid are fixed at 10001 rather than left to Alpine's system range.
# docker/run.sh grants this user the host's data directory, and this group
# read-write access to config.yaml and read access to secret.key; a number in
# the low hundreds is likely to belong to a real account on a Linux host, and
# that account would get the same access.
RUN apk add --no-cache ca-certificates \
 && addgroup -S -g 10001 app \
 && adduser -S -u 10001 -G app -h /app -s /sbin/nologin app

WORKDIR /app

COPY --from=builder /out/server ./
COPY --from=restic /restic /usr/local/bin/restic
COPY --from=rclone /rclone /usr/local/bin/rclone
COPY --from=clients / ./clients/

# Which build this is, passed by docker/lib.sh and read from beside the binary,
# so `docker exec <name> /app/server version` is as informative as a portable
# binary. It is written here and not compiled in: the values change on every
# run of the scripts, and compiling the server again takes minutes.
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
ARG SKILL=
ARG SKILL_COMMIT=
RUN printf 'version=%s\ncommit=%s\ndate=%s\nskill=%s\nskill_commit=%s\n' \
    "$VERSION" "$COMMIT" "$BUILD_DATE" "$SKILL" "$SKILL_COMMIT" > build-info

# There is no ENV here, and no config.yaml or secret.key in the image
# (.dockerignore keeps them out -- an image layer is forever, and a key in
# one is everyone's). docker/run.sh mounts the project's config/config.yaml
# (writable) and config/secret.key (read-only) into /app/config at run time,
# so one image serves any deployment. Most settings apply while it runs --
# from the owner's Settings screen, or by editing config.yaml on the host;
# the rest need a restart, never a rebuild.
#
# server.static_dir (./static, i.e. /app/static) does not exist in this
# image, so the embedded frontend is used. Mounting over it, or putting a
# language.yaml in the data directory, is the supported way to run the shipped
# UI with different wording:
#   -v ./config/language.yaml:/app/data/language.yaml:ro

# Only the data directory is writable, and only by the app user. Everything
# else stays owned by root and read-only to the process -- so even a bug that
# lets someone run code in here cannot rewrite the binary or the frontend.
# docker/run.sh mounts /app/data as a volume and runs the container with
# --read-only, which is what makes that guarantee real rather than a
# convention.
# /app/config is only a mount point for config.yaml and secret.key; it stays
# root's. That is why the container rewrites config.yaml in place rather than
# by renaming a new file over it.
# /repos and /run/restic are where docker/run.sh mounts the restic repos and
# their password files, read-only, and /slots is where drives come and go. A
# drive there is read-only unless docker/slots.sh mounted it with --writable.
RUN mkdir -p /app/data /app/config /repos /run/restic /run/rclone /slots && chown app:app /app/data

# Note: this ownership survives into a *named* volume, but a bind mount
# shadows it with the host's ownership. docker/run.sh uses a bind mount, so the
# database stays visible on the host for backups, and chowns that directory to
# this user before starting the container. Running this image against a bind
# mount without that step fails with "permission denied" on the database.

USER app

# No EXPOSE: the port is server.port in config.yaml, and docker/run.sh
# publishes it from there. A hardcoded EXPOSE would be stale documentation
# the first time someone changed it.
#
# `/app/server health` reads the same config.yaml for the port and asks
# /api/health, which touches nothing -- so a slow database query can never get
# a healthy container killed.
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD ["/app/server", "health"]

ENTRYPOINT ["/app/server"]
