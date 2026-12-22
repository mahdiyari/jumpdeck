# Build context: repository root (see deploy/compose.yaml). Everything compiles on the building machine's own
# architecture, for the target one.
FROM --platform=$BUILDPLATFORM node:24-alpine AS ui
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY web/ ./
RUN npm run build

# jumpdeck-agent for the hosts (Rust, static musl, linked by rust-lld).
FROM --platform=$BUILDPLATFORM rust:1-alpine AS agent
RUN rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl arm-unknown-linux-musleabihf
WORKDIR /src/agent
COPY agent/ ./
RUN --mount=type=cache,target=/usr/local/cargo/registry --mount=type=cache,target=/src/agent/target \
    mkdir /agents && sh build.sh /agents

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
# Go sources only; the go-build cache mount keeps unchanged packages (deps, sqlite) compiled across builds.
COPY cmd cmd
COPY internal internal
COPY web/embed.go web/
COPY --from=ui /src/web/dist web/dist
COPY --from=agent /agents/ internal/term/agents/
COPY LICENSE deploy/licenses.sh ./
COPY web/public/fonts/LICENSE-* web/public/fonts/
COPY web/src/fonts/LICENSE-* web/src/fonts/
RUN --mount=type=cache,target=/go/pkg/mod sh licenses.sh >> web/dist/licenses.txt
ARG TARGETARCH VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/mahdiyari/jumpdeck/internal/update.Version=$VERSION" -o /jumpdeck ./cmd/jumpdeck && mkdir -p /data

# Only the binary, for dev/release.sh.
FROM scratch AS binary
COPY --from=build /jumpdeck /

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /jumpdeck /jumpdeck
COPY --from=build --chown=65532:65532 /data /data
USER 65532:65532
ENV JUMPDECK_ADDR=0.0.0.0:8080 JUMPDECK_DATA=/data
EXPOSE 8080
VOLUME /data
ENTRYPOINT ["/jumpdeck"]
