# syntax=docker/dockerfile:1
FROM golang:1.25.7-bookworm AS build

ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64
WORKDIR /usr/src/ai-forge

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG AI_FORGE_VERSION=unknown
RUN go build -trimpath -ldflags "-X main.version=${AI_FORGE_VERSION}" \
    -o /usr/local/bin/ai-forge ./cmd/ai-forge

FROM debian:bookworm-slim AS runtime

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd -g 1000 ai-forge \
    && useradd -m -u 1000 -g ai-forge ai-forge

COPY --from=build /usr/local/bin/ai-forge /usr/local/bin/ai-forge

USER 1000:1000
WORKDIR /home/ai-forge
CMD ["ai-forge"]
