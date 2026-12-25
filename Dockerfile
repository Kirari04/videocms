# syntax=docker/dockerfile:1.7


FROM --platform=$BUILDPLATFORM oven/bun:1.4.5@sha256:3aa040e5445efa09d75bb428a64ba50db13e2b3ac9b6b0c7f145615f62b2ee18 AS frontend_build

WORKDIR /app

ARG CHANNEL=beta

COPY videocms-frontend/package.json videocms-frontend/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache \
    bun install --frozen-lockfile

COPY videocms-frontend/ .

RUN printf '%s\n' \
    'NUXT_PUBLIC_API_URL=/api' \
    'NUXT_PUBLIC_BASE_URL=' \
    'NUXT_PUBLIC_DEMO=false' \
    "NUXT_PUBLIC_RELEASE_CHANNEL=${CHANNEL}" \
    > .env

RUN bun run generate

FROM --platform=$TARGETPLATFORM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS go_build

WORKDIR /build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=v0.0.0-dev
ARG CHANNEL=dev

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# Keep frontend, documentation, and repository metadata out of the Go build
# cache key. Add new top-level Go package directories here when introduced.
COPY *.go ./
COPY app ./app
COPY auth ./auth
COPY background ./background
COPY cmd ./cmd
COPY config ./config
COPY configdb ./configdb
COPY controllers ./controllers
COPY download ./download
COPY helpers ./helpers
COPY inits ./inits
COPY logic ./logic
COPY mediacache ./mediacache
COPY middlewares ./middlewares
COPY models ./models
COPY routes ./routes
COPY services ./services
COPY sharing ./sharing
COPY storage ./storage
COPY traffic ./traffic

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out && \
    CGO_ENABLED=1 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build \
    -ldflags "-linkmode external -extldflags -static -X ch/kirari04/videocms/config.VERSION=${VERSION}" \
    -o /out/videocms \
    ./main.go

FROM scratch AS binary

COPY --from=go_build /out/videocms /videocms

FROM --platform=$TARGETPLATFORM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

WORKDIR /app

RUN apk upgrade --no-cache && apk add --no-cache ffmpeg su-exec 'busybox>=1.38.0-r13' && \
    addgroup -g 10001 -S videocms && adduser -S -D -H -u 10001 -G videocms videocms && \
    install -d -o videocms -g videocms videos database logs

ARG VERSION=v0.0.0-dev
ARG CHANNEL=dev
ARG DOCKER_IMAGE_TAG=kirari04/videocms:dev

LABEL org.opencontainers.image.title="VideoCMS" \
      org.opencontainers.image.description="Self-hosted video content management system" \
      org.opencontainers.image.source="https://github.com/Kirari04/videocms" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.ref.name="${DOCKER_IMAGE_TAG}" \
      ch.kirari04.videocms.channel="${CHANNEL}"

COPY --from=go_build /out/videocms ./videocms
COPY --chmod=755 build/docker-launch.sh ./main.bin

COPY ./views ./views/
COPY ./public ./public/
COPY --from=frontend_build /app/.output/public ./public/

VOLUME /app/videos
VOLUME /app/database

ENV Host=:3000
ENV FolderVideoQualitysPriv=./videos/qualitys
ENV FolderVideoQualitysPub=/videos/qualitys
ENV FolderVideoUploadsPriv=./videos/uploads
ENV StorageScratchDir=./videos/scratch
ENV StatsDriveName=nvme0n1

EXPOSE 3000

CMD ["./main.bin", "serve:main"]
