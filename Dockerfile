# syntax=docker/dockerfile:1
# Каркас M1: координатор и исполнитель собираются из одного исходника в разные образы.
# Версии фиксируются аргументами, чтобы стенд и прод повторяли проверенную сборку.

ARG GO_VERSION=1.27.4
ARG GO_IMAGE=golang:1.27-bookworm
ARG BASE_IMAGE=debian:bookworm-slim
ARG NODE_IMAGE=node:22-bookworm
ARG KILO_VERSION=7.8.32
ARG GH_VERSION=2.106.1

FROM ${GO_IMAGE} AS build
ARG GO_VERSION
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY Makefile ./
COPY cmd ./cmd
RUN CGO_ENABLED=0 make build

# Координатор: статический бинарник, git и сертификаты. База и журнал — в /data/km.
FROM ${BASE_IMAGE} AS coordinator
ARG REVISION
LABEL org.opencontainers.image.revision="${REVISION}"
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 km \
    && useradd --uid 10001 --gid km --home-dir /home/km --create-home --shell /usr/sbin/nologin km \
    && mkdir -p /data/km \
    && chown km:km /data/km
COPY --from=build /src/bin/kilo-man /usr/local/bin/kilo-man
USER km
WORKDIR /home/km
ENTRYPOINT ["kilo-man"]

# Исполнитель: Kilo CLI, Go, git, gh и make — стек тестового ТП. Пользователь с uid 1000
# совпадает с владельцем постоянных каталогов стенда; сессии и конфигурация Kilo — в /home/kilo.
FROM ${NODE_IMAGE} AS executor
ARG REVISION
ARG GO_VERSION
ARG KILO_VERSION
ARG GH_VERSION
LABEL org.opencontainers.image.revision="${REVISION}"
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl git make procps xz-utils \
    && curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.deb" -o /tmp/gh.deb \
    && apt-get install -y --no-install-recommends /tmp/gh.deb \
    && rm -f /tmp/gh.deb \
    && curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" | tar -C /usr/local -xz \
    && rm -rf /var/lib/apt/lists/*
ENV PATH=/usr/local/go/bin:/usr/local/bin:$PATH
RUN npm install -g --omit=dev "@kilocode/cli@${KILO_VERSION}"
COPY --from=build /src/bin/kilo-man /usr/local/bin/kilo-man
RUN mkdir -p /home/kilo/.local/share/kilo /home/kilo/.local/state/kilo /home/kilo/.config/kilo \
    /home/kilo/go /home/kilo/.cache /work /var/log/kilo-man \
    && chown -R node:node /home/kilo /work /var/log/kilo-man
ENV HOME=/home/kilo
RUN git config --global credential.helper '!gh auth git-credential' \
    && git config --global --add safe.directory '*'
USER node
WORKDIR /work
ENTRYPOINT ["kilo-man", "executor"]
CMD ["--listen", ":8080", "--logs", "/var/log/kilo-man"]
