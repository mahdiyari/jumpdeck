# Build context: repository root (see deploy/compose.yaml).
FROM node:24-alpine AS ui
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
# Go sources only; the go-build cache mount keeps unchanged packages (deps, sqlite) compiled across builds.
COPY cmd cmd
COPY internal internal
COPY web/embed.go web/
COPY --from=ui /src/web/dist web/dist
# go generate builds jumpdeck-agent for the hosts; Jumpdeck embeds it.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go generate ./internal/term \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /jumpdeck ./cmd/jumpdeck && mkdir -p /data

FROM scratch
COPY --from=build /jumpdeck /jumpdeck
COPY --from=build --chown=65532:65532 /data /data
USER 65532:65532
ENV JUMPDECK_ADDR=0.0.0.0:8080 JUMPDECK_DATA=/data
EXPOSE 8080
VOLUME /data
ENTRYPOINT ["/jumpdeck"]
