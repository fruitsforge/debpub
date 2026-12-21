# syntax=docker/dockerfile:1

ARG GO_VERSION=1.27.1
ARG UBUNTU_VERSION=26.04

# ==========================================
# Stage 1: Build static Go binary
# ==========================================
FROM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

RUN apk add --no-cache git ca-certificates

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=0.0.4
ARG GIT_COMMIT=none
ARG BUILD_DATE=unknown

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X github.com/fruitsforge/debpub/internal/version.Version=${VERSION} -X github.com/fruitsforge/debpub/internal/version.GitCommit=${GIT_COMMIT} -X github.com/fruitsforge/debpub/internal/version.BuildDate=${BUILD_DATE}" \
    -o /bin/debpub .

# ==========================================
# Stage 2: Integration test environment
# ==========================================
FROM ubuntu:${UBUNTU_VERSION} AS test-env

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    apt-utils \
    dpkg-dev \
    gnupg \
    ca-certificates \
    curl \
    openssh-client \
    jq \
    git \
    && rm -rf /var/lib/apt/lists/*

# Copy Go toolchain from builder stage
COPY --from=builder /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"

COPY --from=builder /bin/debpub /usr/local/bin/debpub

WORKDIR /workspace
ENTRYPOINT ["debpub"]

# ==========================================
# Stage 3: Production Runtime Image (Ubuntu 26.04 LTS)
# Minimal non-root runtime with GPG and CA certificates
# ==========================================
FROM ubuntu:${UBUNTU_VERSION} AS final

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    gnupg \
    tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system debpub \
    && useradd --system --gid debpub --create-home debpub \
    && mkdir -p /workspace /home/debpub/.gnupg /home/debpub/.ssh \
    && chown -R debpub:debpub /workspace /home/debpub \
    && chmod 0700 /home/debpub/.gnupg /home/debpub/.ssh

COPY --from=builder /bin/debpub /usr/local/bin/debpub

WORKDIR /workspace
USER debpub

ENTRYPOINT ["debpub"]
CMD ["--help"]
